package server

import (
 "context"
 "crypto/sha256"
 "crypto/subtle"
 "encoding/hex"
 "encoding/json"
 "fmt"
 "net/http"
 "reflect"
 "time"

 "github.com/amxv/stremio-catalog-mcp/pkg/catalog"
 "github.com/amxv/stremio-catalog-mcp/pkg/stremio"
)

const trialShowID="tt1196946"
const trialVideoID="tt1196946:4:11"

func trialFingerprint(p stremio.PlaybackImportPlan, source traktPlayback) (string,error) {
 b,e:=json.Marshal(struct{
  Snapshot map[string]json.RawMessage
  Offset,Duration int64
  VideoID string
  Paused time.Time
  Percent float64
 }{p.Snapshot,p.OffsetMS,p.DurationMS,p.VideoID,source.PausedAt,source.Percent})
 if e!=nil{return "",e};sum:=sha256.Sum256(b);return hex.EncodeToString(sum[:]),nil
}

func (c traktConfig) mentalistTrial(w http.ResponseWriter,r *http.Request,ctx context.Context) {
 // Explicit private setup-key authorization has already been verified.
 // Restrict this trial to one fixed episode, never arbitrary user input.
 rt:=runtimeFromEnv()
 h:=stremio.HistoryAccount{API:rt.Account}
 if rt.Store==nil||!bridgeMode(){http.Error(w,"Trial unavailable",503);return}
 now:=time.Now().UTC()
 progress,err:=c.playback(ctx,now)
 if err!=nil {http.Error(w,"Trakt playback unavailable",503);return}
 var selected *traktPlayback
 for i:=range progress {if progress[i].VideoID==trialVideoID {selected=&progress[i];break}}
 if selected==nil {http.Error(w,"No confirmed partial playback for The Mentalist S4E11",409);return}
 // Validate exact canonical episode identification, not title matching.
 meta,err:=(stremio.MetadataClient{}).Fetch(ctx,"series",trialShowID)
 if err!=nil{http.Error(w,"Stremio episode metadata unavailable",503);return}
 record,err:=h.GetOne(ctx,trialShowID)
 if err!=nil {http.Error(w,"Stremio history unavailable",503);return}
 plan,err:=stremio.PlanExistingEpisodePlayback(record,meta,trialVideoID,selected.Percent,selected.EstimatedDurationMS,selected.PausedAt,now)
 if err!=nil {http.Error(w,"Trial refused: "+err.Error()+". No watch state changed.",409);return}
 fingerprint,err:=trialFingerprint(plan,*selected)
 if err!=nil{http.Error(w,"Trial unavailable",503);return}
 if r.PostForm.Get("intent")=="trial-preview" {
  w.Header().Set("Content-Type","text/html; charset=utf-8")
  fmt.Fprintf(w,`<!doctype html><html lang="en"><meta charset="utf-8"><title>One episode trial</title><h1>The Mentalist — S4E11</h1><p>Trakt progress: %.1f%%. Proposed Stremio position: %d:%02d of %d:%02d. The runtime may be an estimate for a different cut.</p><p>No newer or conflicting Stremio progress found at preview time. No change yet. Close Stremio on all devices (do not play or switch episodes) before applying. Only this episode's position will be updated, with a private encrypted backup first. Stremio does not support atomic conditional writes.</p><form method="post" action="/trakt/setup"><input type="hidden" name="fingerprint" value="%s"><label>Setup key <input type="password" name="key" required autocomplete="off"></label><button name="intent" value="trial-apply">Apply single episode import</button></form>`,selected.Percent,plan.OffsetMS/60000,(plan.OffsetMS/1000)%60,plan.DurationMS/60000,(plan.DurationMS/1000)%60,fingerprint)
  return
 }
 if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("fingerprint")),[]byte(fingerprint))!=1{http.Error(w,"Preview changed; no state modified. Preview again.",409);return}
 // One-shot backup is encrypted using the existing private setup key. Keep
 // the guard even after unexpected responses, so retries cannot overwrite.
 backup:=&catalog.RedisStore{URL:rt.Store.URL,Token:rt.Store.Token,Key:c.key("mentalist-s4e11-trial-backup"),Client:rt.Store.Client}
 lock,err:=traktRandom()
 if err!=nil{http.Error(w,"Trial unavailable",503);return}
 ok,err:=backup.AcquireSyncLock(ctx,lock)
 if err!=nil||!ok{http.Error(w,"Trial already running or unavailable",409);return}
 defer func(){x,cancel:=context.WithTimeout(context.Background(),3*time.Second);defer cancel();_ = backup.ReleaseSyncLock(x,lock)}()
 raw,err:=json.Marshal(struct{Before map[string]json.RawMessage; Fingerprint string; At time.Time}{plan.Snapshot,fingerprint,now})
 if err!=nil{http.Error(w,"Backup failed; no change",503);return}
 enc,err:=c.seal(raw)
 if err!=nil{http.Error(w,"Backup failed; no change",503);return}
 ok,err=backup.CAS(ctx,"",enc)
 if err!=nil||!ok{http.Error(w,"Trial already attempted or backup unavailable; no new write",409);return}
 // A final fresh read narrows, but cannot eliminate, the race with a player.
 latest,err:=h.GetOne(ctx,trialShowID)
 if err!=nil{http.Error(w,"Backup saved; final Stremio check failed. No write attempted.",503);return}
 fresh,ferr:=stremio.PlanExistingEpisodePlayback(latest,meta,trialVideoID,selected.Percent,plan.DurationMS,selected.PausedAt,now)
 if ferr!=nil||!reflect.DeepEqual(plan.Snapshot,fresh.Snapshot){http.Error(w,"Backup saved; Stremio changed. No write attempted.",409);return}
 if err=h.Put(ctx,plan.Item);err!=nil{http.Error(w,"Write not confirmed; backup retained. Do not retry automatically.",503);return}
 after,err:=h.GetOne(ctx,trialShowID)
 if err!=nil||after==nil||after.State.VideoID!=trialVideoID||after.State.TimeOffset!=plan.OffsetMS||after.State.Duration!=plan.DurationMS||after.State.Watched!=record.State.Watched||after.State.FlaggedWatched!=record.State.FlaggedWatched||after.State.TimesWatched!=record.State.TimesWatched||after.Removed!=record.Removed||after.Temp!=record.Temp {
  http.Error(w,"Write submitted but verification failed; backup retained. Do not retry automatically.",503);return
 }
 w.Header().Set("Content-Type","text/plain; charset=utf-8")
 fmt.Fprintf(w,"Verified single-episode import: The Mentalist S4E11, %.1f%%. Encrypted original saved. Existing watched flags unchanged. No other title or Home row changed. Native player resume still needs device testing.",selected.Percent)
}
