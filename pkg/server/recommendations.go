package server

import (
 "context"
 "encoding/json"
 "fmt"
 "io"
 "math"
 "net/http"
 "os"
 "reflect"
 "sort"
 "strings"
 "time"

 "github.com/amxv/stremio-catalog-mcp/pkg/catalog"
 "github.com/amxv/stremio-catalog-mcp/pkg/recommend"
 "github.com/amxv/stremio-catalog-mcp/pkg/stremio"
)

const recommendationDestination = "https://stremio-curator-backend.vercel.app/recommendations/tick"

type recommendationPreview struct {
 At time.Time `json:"at"`
 Seeds int `json:"seeds"`
 TraktWatches int `json:"trakt_watches,omitempty"`
 TraktWatchlist int `json:"trakt_watchlist,omitempty"`
 WatchlistSeeds int `json:"watchlist_seeds,omitempty"`
 Candidates int `json:"candidates"`
 Rows []catalog.Row `json:"rows"`
}
type recommendationReport struct {
 Mode string `json:"mode"`
 Result string `json:"result"`
 Seeds int `json:"seed_count"`
 TraktWatches int `json:"trakt_watch_count,omitempty"`
 TraktWatchlist int `json:"trakt_watchlist_count,omitempty"`
 WatchlistSeeds int `json:"watchlist_seed_count,omitempty"`
 Candidates int `json:"candidate_count"`
 Rows map[string]int `json:"row_counts,omitempty"`
 Installed bool `json:"installed"`
}
func RecommendationsHandler(w http.ResponseWriter,r *http.Request) {
 w.Header().Set("Cache-Control","no-store")
 w.Header().Set("Content-Type","application/json")
 w.Header().Set("X-Content-Type-Options","nosniff")
 if r.Method!=http.MethodPost {w.WriteHeader(405);return}
 b,e:=io.ReadAll(http.MaxBytesReader(w,r.Body,2048));if e!=nil{w.WriteHeader(400);return}
 if !validCuratorSignature(r.Header.Get("Upstash-Signature"),b,time.Now(),recommendationDestination,os.Getenv("QSTASH_CURRENT_SIGNING_KEY"),os.Getenv("QSTASH_NEXT_SIGNING_KEY")) {w.WriteHeader(401);return}
 var input struct{ Mode string `json:"mode"` }
 if json.Unmarshal(b,&input)!=nil || (input.Mode!="preview"&&input.Mode!="active"){w.WriteHeader(400);return}
 ctx,cancel:=context.WithTimeout(r.Context(),54*time.Second);defer cancel()
 report:=runtimeFromEnv().recommendationTick(ctx,input.Mode,time.Now().UTC())
 // Only counts and fixed diagnostic codes are exposed. No history titles or secrets.
 encoded,_:=json.Marshal(report);fmt.Fprintln(os.Stderr,"recommendations report:",string(encoded))
 if report.Result!="preview_ready"&&report.Result!="updated"&&report.Result!="unchanged"&&report.Result!="throttled"{w.WriteHeader(503)}
 _,_=w.Write(encoded)
}


type recommendationSignal struct {
 ID,Kind string
 Weight float64
 At time.Time
 Watchlist bool
}

// Reserve up to four of the existing twelve seed slots for explicit interest.
// Keep at least eight viewing-history slots when enough history is present.
// Never allow a saved title to replace its stronger watched signal.
func chooseRecommendationSignals(watches []recommendationSignal, interests []traktWatch, now time.Time) []recommendationSignal {
 sort.Slice(watches,func(i,j int)bool{if watches[i].At.Equal(watches[j].At){return watches[i].ID<watches[j].ID};return watches[i].At.After(watches[j].At)})
 sort.Slice(interests,func(i,j int)bool{if interests[i].At.Equal(interests[j].At){return interests[i].ID<interests[j].ID};return interests[i].At.After(interests[j].At)})
 watchedIDs:=map[string]bool{}
 for _,s:=range watches{watchedIDs[s.ID]=true}
 chosen:=[]recommendationSignal{}
 seen:=map[string]bool{}
 byKind:=map[string]int{}
 add:=func(s recommendationSignal)bool{
  if len(chosen)>=12||byKind[s.Kind]>=7||seen[s.ID]{return false}
  chosen=append(chosen,s);byKind[s.Kind]++;seen[s.ID]=true;return true
 }
 for _,s:=range watches{if len(chosen)>=8{break};add(s)}
 interestByKind:=map[string]int{}
 interestCount:=0
 for _,s:=range interests{
  if interestCount>=4{break}
  if watchedIDs[s.ID]||interestByKind[s.Kind]>=2{continue}
  age:=math.Max(0,now.Sub(s.At).Hours()/24)
  // A recent explicit interest is at most 0.30, below meaningful viewing.
  if add(recommendationSignal{ID:s.ID,Kind:s.Kind,Weight:0.15+0.15*math.Exp(-age/90),At:s.At,Watchlist:true}){
   interestCount++;interestByKind[s.Kind]++
  }
 }
 // If the watchlist is empty or overlaps history, fill the remaining slots
 // using the same recency / per-kind limits as the original ranking.
 for _,s:=range watches{if len(chosen)>=12{break};add(s)}
 return chosen
}

func (rt Runtime) recommendationBuild(ctx context.Context,now time.Time)(recommendationPreview,string){
 p:=recommendationPreview{At:now}
 c,e:=recommend.FromEnv();if e!=nil{return p,"credentials_not_configured"}
 account:=rt.Account;account.AuthKey=strings.TrimSpace(account.AuthKey)
 h:=stremio.HistoryAccount{API:account}
 stamps,e:=h.ListIDs(ctx);if e!=nil{return p,"history_index_unavailable"}
 // Exclude the entire existing library, including saved-only titles. No history is written.
 excluded:=map[string]bool{}
 for _,s:=range stamps{excluded[s.ID]=true}
 ids:=[]string{};for _,s:=range stamps[:min(100,len(stamps))]{ids=append(ids,s.ID)}
 if len(ids)==0{return p,"insufficient_history"}
 records,e:=h.Get(ctx,ids);if e!=nil{return p,"history_unavailable"}
 watches:=[]recommendationSignal{}
 var interests []traktWatch
 for _,r:=range records {
  if !catalog.ValidIMDbID(r.ID)||!catalog.ValidType(r.Type)||stremio.IsClearedHistoryItem(r){continue}
  s:=r.State
  // An opened title without meaningful playback does not establish taste.
  if !stremio.RecommendationActivity(r) {continue}
  at,_:=time.Parse(time.RFC3339Nano,s.LastWatched);if at.IsZero(){at,_=time.Parse(time.RFC3339Nano,r.Modified)}
  age:=math.Max(0,now.Sub(at).Hours()/24)
  weight:=0.45+0.55*math.Exp(-age/60)
  if s.TimesWatched==0&&s.FlaggedWatched==0&&s.Watched=="" {weight*=0.75}
  watches=append(watches,recommendationSignal{ID:r.ID,Kind:r.Type,Weight:weight,At:at})
 }
 // Opt-in only: failed Trakt reads preserve the last valid recommendation rows.
 if os.Getenv("TRAKT_HISTORY_ENABLED")=="true" {
  tc,ok:=traktFromEnv(rt);if !ok{return p,"trakt_not_configured"}
  history,err:=tc.watched(ctx);if err!=nil{return p,"trakt_history_unavailable"}
  p.TraktWatches=len(history)
  interests,err=tc.watchlist(ctx);if err!=nil{return p,"trakt_watchlist_unavailable"}
  p.TraktWatchlist=len(interests)
  byID:=map[string]recommendationSignal{}
  for _,s:=range watches{byID[s.ID]=s}
  for _,s:=range history{
   excluded[s.ID]=true
   age:=math.Max(0,now.Sub(s.At).Hours()/24)
   weight:=0.45+0.55*math.Exp(-age/60)
   previous,exists:=byID[s.ID];if !exists||s.At.After(previous.At){byID[s.ID]=recommendationSignal{ID:s.ID,Kind:s.Kind,Weight:weight,At:s.At}}
  }
  watches=nil;for _,s:=range byID{watches=append(watches,s)}
 }
 chosen:=chooseRecommendationSignals(watches,interests,now)
 seedResults:=make([]recommend.Seed,len(chosen))
 recommend.ForEach(len(chosen),6,func(i int){s:=chosen[i];t,e:=c.Find(ctx,s.Kind,s.ID);if e==nil{seedResults[i]=recommend.Seed{Title:t,Weight:s.Weight}}})
 seeds:=[]recommend.Seed{};for i,s:=range seedResults{if s.Title.ID>0{seeds=append(seeds,s);if chosen[i].Watchlist{p.WatchlistSeeds++}}}
 p.Seeds=len(seeds);if p.Seeds<2{return p,"insufficient_resolved_history"}
 pool,e:=c.Pool(ctx,seeds,nil,now);if e!=nil{return p,"candidate_pool_unavailable"}
 // Resolve IDs concurrently before ranking, then exclude the user's entire library.
 candidates:=make([]recommend.Title,len(pool))
 recommend.ForEach(len(pool),12,func(i int){t,e:=c.ResolveIMDb(ctx,pool[i]);if e==nil&&!excluded[t.IMDb]{candidates[i]=t}})
 items:=[]recommend.Title{};for _,s:=range seeds{items=append(items,s.Title)}
 for _,t:=range candidates{if t.ID>0{items=append(items,t);p.Candidates++}}
 if p.Candidates<12{return p,"insufficient_resolved_candidates"}
 if c.Embed(ctx,items)!=nil{return p,"ai_unavailable"}
 vectors:=map[string][]float64{};for _,t:=range items{vectors[t.Key()]=t.Vector}
 for i:=range seeds{seeds[i].Title.Vector=vectors[seeds[i].Title.Key()]}
 for i:=range candidates{candidates[i].Vector=vectors[candidates[i].Key()]}
 p.Rows=recommend.Select(seeds,candidates,excluded,now)
 if !usableRecommendations(p){return p,"insufficient_ranked_titles"}
 return p,"preview_ready"
}
func usableRecommendations(p recommendationPreview)bool{
 if p.Seeds<2||p.Candidates<12||len(p.Rows)!=10|| (catalog.State{Rows:p.Rows}).Validate()!=nil{return false}
 top:=0;seen:=map[string]bool{}
 for _,r:=range p.Rows {
  if !strings.HasPrefix(r.ID,"row_personal_"){return false}
  if strings.HasSuffix(r.ID,"_top"){top+=len(r.Items)}
  for _,item:=range r.Items{if seen[item.ID]{return false};seen[item.ID]=true}
 }
 return top>=8
}
func (rt Runtime) recommendationTick(ctx context.Context,mode string,now time.Time) recommendationReport{
 report:=recommendationReport{Mode:mode,Result:"unavailable"}
 if rt.Store==nil||!bridgeMode(){return report}
 cacheVersion:=":personal-preview-v1";if os.Getenv("TRAKT_HISTORY_ENABLED")=="true"{cacheVersion=":personal-preview-trakt-watchlist-v2"}
 cache:=&catalog.RedisStore{URL:rt.Store.URL,Token:rt.Store.Token,Key:rt.Store.Key+cacheVersion}
 raw,e:=cache.Load(ctx);if e!=nil{return report}
 p:=recommendationPreview{}
 fresh:=raw!=""&&json.Unmarshal([]byte(raw),&p)==nil&&now.Sub(p.At)>=0&&now.Sub(p.At)<5*time.Hour&&usableRecommendations(p)
 // A single refresh attempt per five hours even if the provider or scheduler retries.
 if !fresh {
  throttle,e:=rt.Store.Do(ctx,"SET",rt.Store.Key+":personal-attempt-v1","1","NX","EX",18000)
  if e!=nil{return report};if string(throttle)!=`"OK"`{report.Result="throttled";return report}
  var status string;p,status=rt.recommendationBuild(ctx,now);if status!="preview_ready"{report.Result=status;return report}
  encoded,e:=json.Marshal(p);if e!=nil{return report};ok,e:=cache.CAS(ctx,raw,string(encoded));if e!=nil||!ok{return report}
 }
 report.Seeds=p.Seeds;report.TraktWatches=p.TraktWatches;report.TraktWatchlist=p.TraktWatchlist;report.WatchlistSeeds=p.WatchlistSeeds;report.Candidates=p.Candidates;report.Rows=map[string]int{}
 for _,r:=range p.Rows{report.Rows[r.ID]=len(r.Items)}
 report.Result="preview_ready";if mode=="preview"{return report}
 result,installed:=rt.publishRecommendations(ctx,p)
 report.Result=result;report.Installed=installed;return report
}

func (rt Runtime) publishRecommendations(ctx context.Context,p recommendationPreview)(string,bool){
 if !usableRecommendations(p){return "invalid_preview",false}
 token,e:=catalog.NewID();if e!=nil{return "lock_unavailable",false}
 ok,e:=rt.Store.AcquireSyncLock(ctx,token);if e!=nil||!ok{return "account_busy",false}
 defer func(){c,cancel:=context.WithTimeout(context.Background(),3*time.Second);defer cancel();_=rt.Store.ReleaseSyncLock(c,token)}()
 sportsStore:=&catalog.RedisStore{URL:rt.Store.URL,Token:rt.Store.Token,Key:rt.Store.Key+":sports-v1"}
 sportsRaw,e:=sportsStore.Load(ctx);if e!=nil||sportsRaw==""{return "sports_state_unavailable",false}
 var sports sportsState
 if json.Unmarshal([]byte(sportsRaw),&sports)!=nil||!sports.ReinstallReconciled{return "sports_reconciliation_required",false}
 current,e:=rt.Account.Get(ctx);if e!=nil{return "account_unavailable",false}
 pos:=-1
 for i,d:=range current{if sportsID(d)==stremio.AddonID{if pos!=-1{return "duplicate_recommender",false};pos=i}}
 // A Stremio refresh may normalize a successful install's manifest. Reconcile
 // only our own one-shot in-flight installation and only when both exact layout
 // fingerprints, the configured feed URL and the catalog definitions match.
 if sports.Pending {
  if pos<0{return "install_reconciliation_required",false}
  return rt.reconcilePersonalInstall(ctx,sportsStore,sportsRaw,sports,current,pos,p)
 }
 // Require the established baseline and exact promoted hash when applicable.
 other,e:=sportsMove(current,!sports.Promoted);if e!=nil{return "layout_changed",false}
 if sports.Promoted&&(orderHash(current)!=sports.PromotedOrder||orderHash(other)!=sports.BaseOrder){return "layout_changed",false}
 raw,e:=rt.Store.Load(ctx);if e!=nil{return "storage_unavailable",false}
 var old catalog.State;if raw!=""&&json.Unmarshal([]byte(raw),&old)!=nil{return "invalid_catalog_storage",false}
 next:=old;next.Rows=append([]catalog.Row(nil),p.Rows...)
 // Preserve unrelated hidden rows, but never accidentally enable unrelated custom catalogues.
 for _,r:=range old.Rows{if !strings.HasPrefix(r.ID,"row_personal_"){if !r.Hidden{return "unrelated_custom_rows",false};next.Rows=append(next.Rows,r)}}
 if next.Validate()!=nil{return "invalid_catalog_storage",false}
 manifestURL,e:=stremio.ManifestURL(rt.BaseURL,rt.FeedToken);if e!=nil{return "feed_unavailable",false}
 if !reflect.DeepEqual(old.Rows,next.Rows){next.Revision++}
 encoded,e:=json.Marshal(next);if e!=nil{return "storage_unavailable",false}
 if pos!=-1 {
  want:=0;if sports.Promoted{want=1}
  if pos!=want||current[pos].TransportURL!=manifestURL{return "recommender_layout_changed",false}
  // Fixed row IDs and names; update contents only, never rewrite the account on refresh.
  if reflect.DeepEqual(old.Rows,next.Rows){return "unchanged",true}
  ok,e:=rt.Store.CAS(ctx,raw,string(encoded));if e!=nil||!ok{return "catalog_conflict",false};return "updated",true
 }
 // First installation only. Back up the existing account, preserve every descriptor,
 // and adapt sports' exact restoration hashes. Pending or uncertain writes fail closed.
 if len(current)!=21{return "unexpected_addon_count",false}
 manifest,e:=json.Marshal(stremio.BuildManifest(next));if e!=nil{return "invalid_manifest",false}
 entry:=stremio.Descriptor{Manifest:manifest,TransportURL:manifestURL,TransportName:"http",Flags:json.RawMessage(`{"official":false,"protected":false}`)}
 insert:=0;if sports.Promoted{insert=1}
 desired:=append([]stremio.Descriptor(nil),current[:insert]...);desired=append(desired,entry);desired=append(desired,current[insert:]...)
 inverse,e:=sportsMove(desired,!sports.Promoted);if e!=nil{return "invalid_layout",false}
 latest,e:=rt.Account.Get(ctx);if e!=nil||!reflect.DeepEqual(latest,current){return "account_changed",false}
 if rt.Account.BeforeReplace==nil||rt.Account.BeforeReplace(ctx,latest)!=nil{return "backup_failed",false}
 guard:=&catalog.RedisStore{URL:rt.Store.URL,Token:rt.Store.Token,Key:rt.Store.Key+":personal-install-v1"}
 ok,e=guard.CAS(ctx,"","started");if e!=nil||!ok{return "install_reconciliation_required",false}
 ok,e=rt.Store.CAS(ctx,raw,string(encoded));if e!=nil||!ok{return "catalog_conflict",false}
 if sports.Promoted{sports.PromotedOrder=orderHash(desired);sports.BaseOrder=orderHash(inverse)}else{sports.BaseOrder=orderHash(desired);sports.PromotedOrder=orderHash(inverse)}
 sports.Pending=true
 pending,_:=json.Marshal(sports);ok,e=sportsStore.CAS(ctx,sportsRaw,string(pending));if e!=nil||!ok{return "sports_conflict",false}
 _=rt.Account.Set(ctx,desired)
 verified,e:=rt.Account.Get(ctx)
 if e!=nil||!reflect.DeepEqual(verified,desired){return "install_outcome_uncertain",false}
 sports.Pending=false;done,_:=json.Marshal(sports);ok,e=sportsStore.CAS(ctx,string(pending),string(done));if e!=nil||!ok{return "sports_reconciliation_required",false}
 _,_=guard.CAS(ctx,"started","verified")
 return "updated",true
}

func (rt Runtime) reconcilePersonalInstall(ctx context.Context,sportsStore *catalog.RedisStore,sportsRaw string,sports sportsState,current []stremio.Descriptor,pos int,p recommendationPreview)(string,bool){
 guard:=&catalog.RedisStore{URL:rt.Store.URL,Token:rt.Store.Token,Key:rt.Store.Key+":personal-install-v1"}
 g,e:=guard.Load(ctx);if e!=nil||g!="started"||len(current)!=22{return "install_reconciliation_required",false}
 want:=0;if sports.Promoted{want=1};if pos!=want{return "install_reconciliation_required",false}
 manifestURL,e:=stremio.ManifestURL(rt.BaseURL,rt.FeedToken)
 if e!=nil||current[pos].TransportURL!=manifestURL{return "feed_mismatch",false}
 inverse,e:=sportsMove(current,!sports.Promoted);if e!=nil{return "layout_changed",false}
 base,promoted:=orderHash(current),orderHash(inverse);if sports.Promoted{base,promoted=promoted,base}
 if base!=sports.BaseOrder||promoted!=sports.PromotedOrder{return "layout_changed",false}
 stored,e:=rt.Manager.Read(ctx);if e!=nil{return "storage_unavailable",false}
 rows:=[]catalog.Row{};for _,r:=range stored.Rows{if strings.HasPrefix(r.ID,"row_personal_"){rows=append(rows,r)}else if !r.Hidden{return "unrelated_custom_rows",false}}
 if !reflect.DeepEqual(rows,p.Rows){return "stored_rows_mismatch",false}
 expected:=stremio.BuildManifest(stored)
 var installed stremio.Manifest
 if json.Unmarshal(current[pos].Manifest,&installed)!=nil||installed.ID!=expected.ID||installed.Name!=expected.Name||!reflect.DeepEqual(installed.Catalogs,expected.Catalogs)||!reflect.DeepEqual(installed.Resources,expected.Resources)||!reflect.DeepEqual(installed.Types,expected.Types){return "manifest_mismatch",false}
 // Read once more before clearing the shared pending flag. No account write is needed.
 latest,e:=rt.Account.Get(ctx);if e!=nil||orderHash(latest)!=orderHash(current){return "account_changed",false}
 sports.Pending=false;done,_:=json.Marshal(sports)
 ok,e:=sportsStore.CAS(ctx,sportsRaw,string(done));if e!=nil||!ok{return "sports_conflict",false}
 _,_=guard.CAS(ctx,"started","verified")
 return "updated",true
}
