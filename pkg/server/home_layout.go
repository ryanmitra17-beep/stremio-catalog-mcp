package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/amxv/stremio-catalog-mcp/pkg/catalog"
	"github.com/amxv/stremio-catalog-mcp/pkg/stremio"
)

type HomeUpdateResult struct {
	DryRun  bool               `json:"dry_run"`
	Changed bool               `json:"changed"`
	Synced  bool               `json:"synced"`
	Summary []string           `json:"summary"`
	Message string             `json:"message"`
	Layout  stremio.HomeLayout `json:"layout"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

func (rt Runtime) readLayoutStores(ctx context.Context) (string, catalog.State, string, stremio.VisibilityState, error) {
	if rt.Manager.Store == nil || rt.VisibilityStore == nil {
		return "", catalog.State{}, "", stremio.VisibilityState{}, errors.New("catalog and layout storage must both be configured")
	}
	originalCatalogRaw, err := rt.Manager.Store.Load(ctx)
	if err != nil {
		return "", catalog.State{}, "", stremio.VisibilityState{}, err
	}
	state, err := catalog.ParseState(originalCatalogRaw)
	if err != nil {
		return "", catalog.State{}, "", stremio.VisibilityState{}, err
	}
	originalVisibilityRaw, err := rt.VisibilityStore.Load(ctx)
	if err != nil {
		return "", catalog.State{}, "", stremio.VisibilityState{}, err
	}
	visibility, err := stremio.DecodeVisibilityState(originalVisibilityRaw)
	return originalCatalogRaw, state, originalVisibilityRaw, visibility, err
}

func (rt Runtime) homeLayoutGet(ctx context.Context) (stremio.HomeLayout, error) {
	if rt.Account.AuthKey == "" {
		// Preserve offline custom-row positioning even for installations that
		// haven't linked a Stremio account yet.
		state, err := rt.Manager.Read(ctx)
		if err != nil {
			return stremio.HomeLayout{}, err
		}
		return offlineLayout(state)
	}
	addons, err := rt.Account.Get(ctx)
	if err != nil {
		return stremio.HomeLayout{}, err
	}
	_, state, _, visibility, err := rt.readLayoutStores(ctx)
	if err != nil {
		return stremio.HomeLayout{}, err
	}
	return stremio.BuildHomeLayout(addons, state, visibility)
}

func (rt Runtime) homeLayoutUpdate(ctx context.Context, input stremio.HomeUpdateInput, initialGuard ...string) (HomeUpdateResult, error) {
	if rt.Account.AuthKey == "" {
		return rt.offlineHomeUpdate(ctx, input)
	}
	if rt.Store == nil {
		return HomeUpdateResult{}, errors.New("backup and synchronization lock storage is not configured")
	}
	if !input.DryRun {
		lockID, err := catalog.NewID()
		if err != nil {
			return HomeUpdateResult{}, err
		}
		locked, err := rt.Store.AcquireSyncLock(ctx, lockID)
		if err != nil {
			return HomeUpdateResult{}, fmt.Errorf("unable to lock Stremio account layout: %w", err)
		}
		if !locked {
			return HomeUpdateResult{}, errors.New("another Stremio account sync is in progress; retry shortly")
		}
		defer func() {
			unlockCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = rt.Store.ReleaseSyncLock(unlockCtx, lockID)
		}()
	}

	originalAddons, err := rt.Account.Get(ctx)
	if err != nil {
		return HomeUpdateResult{}, err
	}
	catalogRaw, originalCatalog, visibilityRaw, originalVisibility, err := rt.readLayoutStores(ctx)
	if err != nil {
		return HomeUpdateResult{}, err
	}
	var fingerprint string
	if len(initialGuard) != 0 {
		// Include raw descriptors and state in a hash; never expose the raw backup.
		encoded, hashErr := json.Marshal(struct {
			Addons []stremio.Descriptor
			Catalog string
			Visibility string
		}{originalAddons, catalogRaw, visibilityRaw})
		if hashErr != nil { return HomeUpdateResult{}, errors.New("unable to fingerprint current layout") }
		digest := sha256.Sum256(encoded)
		fingerprint = hex.EncodeToString(digest[:])
		if !input.DryRun && (initialGuard[0] == "" || fingerprint != initialGuard[0]) {
			return HomeUpdateResult{}, errors.New("approved preview no longer matches current account; no edits applied")
		}
	}
	manifestURL := ""
	if rt.BaseURL != "" && rt.FeedToken != "" {
		manifestURL, err = stremio.ManifestURL(rt.BaseURL, rt.FeedToken, originalCatalog.Revision+1)
		if err != nil {
			return HomeUpdateResult{}, err
		}
	}
	plan, err := stremio.PlanHomeLayout(originalAddons, originalCatalog, originalVisibility, input, manifestURL)
	if err != nil {
		return HomeUpdateResult{}, err
	}
	view, err := stremio.BuildHomeLayout(plan.Addons, plan.Catalogs, plan.Visibility)
	if err != nil {
		return HomeUpdateResult{}, err
	}
	visibilityChanged := !reflect.DeepEqual(plan.Visibility, originalVisibility)
	changed := plan.AccountChanged || plan.CatalogsChanged || visibilityChanged
	result := HomeUpdateResult{DryRun: input.DryRun, Changed: changed, Summary: plan.Summary, Layout: view, Fingerprint: fingerprint}
	if input.DryRun {
		result.Message = "Preview only; Stremio and Redis were not modified."
		return result, nil
	}
	if !changed {
		result.Message, result.Synced = "Already in the requested layout; nothing changed.", true
		return result, nil
	}
	if !plan.AccountChanged {
		return HomeUpdateResult{}, errors.New("refusing a storage-only layout mutation without a corresponding Stremio update")
	}
	latest, err := rt.Account.Get(ctx)
	if err != nil {
		return HomeUpdateResult{}, err
	}
	if !reflect.DeepEqual(originalAddons, latest) {
		return HomeUpdateResult{}, errors.New("Stremio layout changed during planning; retry rather than overwriting another client's edits")
	}
	if rt.Account.BeforeReplace == nil {
		return HomeUpdateResult{}, errors.New("account backup is not configured; refusing to update Stremio")
	}
	if len(initialGuard) != 0 {
		// Claim a durable one-shot write under the existing synchronization lock.
		// Never automatically retry if the outcome is uncertain.
		guardSuffix := ":curator-xperience-initial-v1"
		if len(initialGuard) == 2 && initialGuard[1] == "sports-reinstall-live-only-v1" { guardSuffix = ":sports-reinstall-live-only-v1" }
		guardStore := &catalog.RedisStore{URL:rt.Store.URL, Token:rt.Store.Token, Key:rt.Store.Key+guardSuffix}
		claimed, guardErr := guardStore.CAS(ctx, "", "started:"+fingerprint)
		if guardErr != nil || !claimed {
			return HomeUpdateResult{}, errors.New("initial board write already attempted or guard unavailable; inspect account before any retry")
		}
	}
	if err := rt.Account.BeforeReplace(ctx, latest); err != nil {
		return HomeUpdateResult{}, fmt.Errorf("account backup failed, no changes saved: %w", err)
	}
	newVisibilityRaw := visibilityRaw
	if visibilityChanged {
		encoded, err := json.Marshal(plan.Visibility)
		if err != nil {
			return HomeUpdateResult{}, err
		}
		newVisibilityRaw = string(encoded)
		ok, err := rt.VisibilityStore.CAS(ctx, visibilityRaw, newVisibilityRaw)
		if err != nil {
			return HomeUpdateResult{}, err
		}
		if !ok {
			return HomeUpdateResult{}, errors.New("visibility settings changed concurrently; retry")
		}
	}
	newCatalogRaw := catalogRaw
	if plan.CatalogsChanged {
		encoded, err := json.Marshal(plan.Catalogs)
		if err != nil {
			return HomeUpdateResult{}, err
		}
		newCatalogRaw = string(encoded)
		ok, err := rt.Manager.Store.CAS(ctx, catalogRaw, newCatalogRaw)
		if err != nil || !ok {
			if visibilityChanged {
				rollbackOK, rollbackErr := rt.VisibilityStore.CAS(ctx, newVisibilityRaw, visibilityRaw)
				if rollbackErr != nil || !rollbackOK {
					return HomeUpdateResult{}, errors.New("catalog edit failed and visibility rollback could not be confirmed; inspect account before retrying")
				}
			}
			if err != nil {
				return HomeUpdateResult{}, err
			}
			return HomeUpdateResult{}, errors.New("custom catalogs changed concurrently; retry")
		}
	}
	rollbackStores := func() error {
		if plan.CatalogsChanged {
			ok, err := rt.Manager.Store.CAS(ctx, newCatalogRaw, catalogRaw)
			if err != nil || !ok {
				return errors.New("custom catalog state could not be rolled back")
			}
		}
		if visibilityChanged {
			ok, err := rt.VisibilityStore.CAS(ctx, newVisibilityRaw, visibilityRaw)
			if err != nil || !ok {
				return errors.New("saved visibility state could not be rolled back")
			}
		}
		return nil
	}

	setErr := rt.Account.Set(ctx, plan.Addons)
	verified, verifyErr := rt.Account.Get(ctx)
	if verifyErr == nil && reflect.DeepEqual(verified, plan.Addons) {
		result.Synced = true
		result.Message = "Layout saved and verified in Stremio. Restart or refresh Stremio devices if they still show the old cached layout."
		return result, nil
	}
	if verifyErr == nil && reflect.DeepEqual(verified, originalAddons) {
		if err := rollbackStores(); err != nil {
			return HomeUpdateResult{}, fmt.Errorf("Stremio did not update and %w; review the saved backup", err)
		}
		if setErr != nil {
			return HomeUpdateResult{}, fmt.Errorf("Stremio rejected the update; local changes rolled back: %w", setErr)
		}
		return HomeUpdateResult{}, errors.New("Stremio did not retain the update; local changes rolled back")
	}
	// An API timeout does not prove the write failed, and another client may
	// have edited the account. Keep our desired local state until reconciled.
	if verifyErr != nil {
		return HomeUpdateResult{}, fmt.Errorf("Stremio update may have applied, but verification failed: %w; account backup retained", verifyErr)
	}
	return HomeUpdateResult{}, errors.New("Stremio returned an unexpected account configuration after the write; account backup retained; no automatic rollback to avoid overwriting concurrent edits")
}

type InitialXperienceInput struct {
	Apply bool `json:"apply,omitempty" jsonschema:"False previews only; true applies the fixed approved initial layout once"`
	ExpectedFingerprint string `json:"expected_fingerprint,omitempty" jsonschema:"Exact fingerprint from the successful preview for apply"`
}

func (rt Runtime) initialXperienceLayout(ctx context.Context, in InitialXperienceInput) (HomeUpdateResult, error) {
	if !bridgeMode() || rt.Account.AuthKey == "" { return HomeUpdateResult{}, errors.New("private authenticated account bridge required") }
	if in.Apply && len(in.ExpectedFingerprint) != 64 { return HomeUpdateResult{}, errors.New("approved preview fingerprint required") }
	var input stremio.HomeUpdateInput
	const approvedPlan = `{"visibility":[{"row":{"addon_id":"com.linvo.cinemeta","catalog_id":"top","type":"movie"},"visible":false},{"row":{"addon_id":"com.linvo.cinemeta","catalog_id":"top","type":"series"},"visible":false},{"row":{"addon_id":"com.linvo.cinemeta","catalog_id":"imdbRating","type":"movie"},"visible":false},{"row":{"addon_id":"com.linvo.cinemeta","catalog_id":"imdbRating","type":"series"},"visible":false},{"row":{"addon_id":"org.sportstors","catalog_id":"sports_cats","type":"sports"},"visible":false},{"row":{"addon_id":"community.yts","catalog_id":"yts","type":"movie"},"visible":false},{"row":{"addon_id":"community.fmovies","catalog_id":"top","type":"movie"},"visible":false},{"row":{"addon_id":"community.stremio.debrid-search","catalog_id":"debridsearch","type":"other"},"visible":false},{"row":{"addon_id":"org.stremio.cinemeta-catalogs-halloweenpopular","catalog_id":"halloweenpopular","type":"movie"},"visible":false},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"streaming_netflix_movies","type":"movie"},"visible":false},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"streaming_netflix_series","type":"series"},"visible":false},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"snoak_latest_netflix_movies","type":"movie"},"visible":false},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"snoak_latest_netflix_series","type":"series"},"visible":false},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"snoak_latest_prime_series","type":"series"},"visible":false},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"snoak_latest_prime_movies","type":"movie"},"visible":false},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"snoak_latest_hbo_series","type":"series"},"visible":false},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"snoak_latest_hbo_movies","type":"movie"},"visible":false},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"snoak_latest_disney_series","type":"series"},"visible":false},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"snoak_latest_disney_movies","type":"movie"},"visible":false},{"row":{"addon_id":"community.sports.fly","catalog_id":"sports_football","type":"sport"},"visible":false},{"row":{"addon_id":"community.sports.fly","catalog_id":"sports_fight","type":"sport"},"visible":false},{"row":{"addon_id":"community.sports.fly","catalog_id":"sports_tennis","type":"sport"},"visible":false},{"row":{"addon_id":"community.sports.fly","catalog_id":"sports_cricket","type":"sport"},"visible":false}],"row_moves":[{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"trending_movies","type":"movie"},"before":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"snoak_top100_movies","type":"movie"}},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"trending_series","type":"series"},"after":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"trending_movies","type":"movie"}},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"new_latest_digital_movies","type":"movie"},"after":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"snoak_top100_series","type":"series"}},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"on_the_air_series","type":"series"},"after":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"new_latest_digital_movies","type":"movie"}},{"row":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"now_playing_movies","type":"movie"},"after":{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","catalog_id":"on_the_air_series","type":"series"}}],"addon_moves":[{"addon_id":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946","before":"com.stremio.torrentio.addon"},{"addon_id":"org.trakt.215c65f7","after":"app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946"}]}`
	if err := json.Unmarshal([]byte(approvedPlan), &input); err != nil { return HomeUpdateResult{}, errors.New("invalid fixed layout plan") }
	input.DryRun = !in.Apply
	return rt.homeLayoutUpdate(ctx, input, in.ExpectedFingerprint)
}

 // hideSportsTodayOnce applies the user-approved sports-only visibility restore after reinstall.
 // Reuses preview fingerprint, durable claim, account backup, verification, and the existing sync lock.
 func (rt Runtime) hideSportsTodayOnce(ctx context.Context) error {
  if !bridgeMode() || rt.Account.AuthKey == "" || rt.Store == nil {return errors.New("private authenticated account bridge required")}
  guard := &catalog.RedisStore{URL:rt.Store.URL,Token:rt.Store.Token,Key:rt.Store.Key+":sports-reinstall-live-only-v1"}
  raw,err:=guard.Load(ctx);if err!=nil{return err};if raw=="done"{return nil};if raw!=""{return errors.New("sports live-only visibility update needs reconciliation")}
  var input stremio.HomeUpdateInput
  const approved = `{"visibility":[{"row":{"addon_id":"community.sports.fly","catalog_id":"sports_today","type":"sport"},"visible":false},{"row":{"addon_id":"community.sports.fly","catalog_id":"sports_football","type":"sport"},"visible":false},{"row":{"addon_id":"community.sports.fly","catalog_id":"sports_fight","type":"sport"},"visible":false},{"row":{"addon_id":"community.sports.fly","catalog_id":"sports_tennis","type":"sport"},"visible":false},{"row":{"addon_id":"community.sports.fly","catalog_id":"sports_cricket","type":"sport"},"visible":false}]}`
  if err=json.Unmarshal([]byte(approved),&input);err!=nil{return err}
  input.DryRun=true;preview,err:=rt.homeLayoutUpdate(ctx,input,"","sports-reinstall-live-only-v1");if err!=nil{return err}
  if !preview.Changed {ok,err:=guard.CAS(ctx,"","done");if err!=nil||!ok{return errors.New("sports live-only guard unavailable")};fmt.Println("sports live-only row already hidden");return nil}
  input.DryRun=false;result,err:=rt.homeLayoutUpdate(ctx,input,preview.Fingerprint,"sports-reinstall-live-only-v1");if err!=nil{return err};if !result.Synced{return errors.New("sports live-only visibility not verified")}
  ok,err:=guard.CAS(ctx,"started:"+preview.Fingerprint,"done");if err!=nil||!ok{return errors.New("sports live-only visibility reconciliation required")};fmt.Println("sports live-only row hidden and verified");return nil
 }
