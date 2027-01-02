package server

import (
 "context"
 "crypto/sha256"
 "encoding/hex"
 "encoding/json"
 "fmt"
 "html"
 "io"
 "net/http"
 "os"
 "sort"
 "time"

 "github.com/amxv/stremio-catalog-mcp/pkg/catalog"
 "github.com/amxv/stremio-catalog-mcp/pkg/stremio"
)

const playbackDestination = "https://stremio-curator-backend.vercel.app/trakt/tick"
const importBatchSize=12
const maxImportWrites=4
type continueCandidate struct {ID,Kind,Title string; Import stremio.ContinueImport}
type importResult struct {Title,VideoID,Status string; OffsetMS int64}
type importReport struct {Result string; Candidates,Checked,Eligible,Updated,Skipped,Failed int; Details []importResult `json:"-"`}

func (c traktConfig) candidates(ctx context.Context,now time.Time)([]continueCandidate,error) {
 paused,err:=c.playback(ctx,now);if err!=nil{return nil,err}
 watched,err:=c.watched(ctx);if err!=nil{return nil,err}
 completed:=map[string]time.Time{}
 for _,s:=range watched {if s.At.After(completed[s.ID]){completed[s.ID]=s.At}}
 byTitle:=map[string]continueCandidate{}
 for _,p:=range paused {
  if p.Percent>=80||!p.PausedAt.After(completed[p.ID]){continue}
  old,ok:=byTitle[p.ID];if ok&&!p.PausedAt.After(old.Import.SourceAt){continue}
  byTitle[p.ID]=continueCandidate{p.ID,p.Kind,p.Title,stremio.ContinueImport{VideoID:p.VideoID,Percent:p.Percent,DurationMS:p.EstimatedDurationMS,SourceAt:p.PausedAt}}
 }
 // Completed shows: consider only recent viewing to avoid filling the board
 // with abandoned shows, and fetch a bounded number of canonical next episodes.
 access,err:=c.access(ctx);if err!=nil{return nil,err}
 sort.Slice(watched,func(i,j int)bool{return watched[i].At.After(watched[j].At)})
 checks:=0;seen:=map[string]bool{}
 for _,s:=range watched {
  if s.Kind!="series"||s.At.Before(now.AddDate(0,0,-14))||s.At.After(now.Add(5*time.Minute))||seen[s.ID]{continue};seen[s.ID]=true
  if p,exists:=byTitle[s.ID];exists&&p.Import.SourceAt.After(s.At){continue}
  if checks>=5{break};checks++
  var progress struct{Next *struct{Season int `json:"season"`; Number int `json:"number"`} `json:"next_episode"`}
  if c.request(ctx,"GET","https://api.trakt.tv/shows/"+s.ID+"/progress/watched",access,nil,&progress)!=nil||progress.Next==nil||progress.Next.Season<=0||progress.Next.Number<=0{continue}
  byTitle[s.ID]=continueCandidate{s.ID,"series","",stremio.ContinueImport{VideoID:fmt.Sprintf("%s:%d:%d",s.ID,progress.Next.Season,progress.Next.Number),SourceAt:s.At,Next:true}}
 }
 out:=make([]continueCandidate,0,len(byTitle))
 for _,x:=range byTitle{out=append(out,x)}
 sort.Slice(out,func(i,j int)bool{if out[i].Import.SourceAt.Equal(out[j].Import.SourceAt){return out[i].ID<out[j].ID};return out[i].Import.SourceAt.After(out[j].Import.SourceAt)})
 return out,nil
}

func importBackupKey(c traktConfig,x continueCandidate) string {
 // A given source event can be attempted at most once even after uncertainty.
 raw,_:=json.Marshal(x.Import);h:=sha256.Sum256(append([]byte(x.ID+"\x00"),raw...))
 return c.key("auto-playback-backup:"+hex.EncodeToString(h[:]))
}

func (c traktConfig) continueTick(ctx context.Context,rt Runtime,mode string,now time.Time) importReport {
 report:=importReport{Result:"unavailable"}
 if !bridgeMode()||rt.Store==nil{return report}
 active:=mode=="active"
 if active&&os.Getenv("TRAKT_PLAYBACK_SYNC_ENABLED")!="true"{report.Result="disabled";return report}
 if active {
  lockStore:=&catalog.RedisStore{URL:rt.Store.URL,Token:rt.Store.Token,Key:c.key("playback-import-lock"),Client:rt.Store.Client}
  lock,err:=traktRandom();if err!=nil{return report}
  ok,err:=lockStore.AcquireSyncLock(ctx,lock);if err!=nil{return report};if !ok{report.Result="busy";return report}
  defer func(){x,cancel:=context.WithTimeout(context.Background(),3*time.Second);defer cancel();_=lockStore.ReleaseSyncLock(x,lock)}()
  // Bound calls and retries; a signed scheduler run is at most once per 9 minutes.
  res,err:=rt.Store.Do(ctx,"SET",c.key("auto-playback-attempt"),"1","NX","EX",540)
  if err!=nil{return report};if string(res)!="\"OK\""{report.Result="throttled";return report}
 }
 candidates,err:=c.candidates(ctx,now);if err!=nil{return report}
 report.Candidates=len(candidates)
 if len(candidates)==0{report.Result="no_candidates";return report}
 start:=0
 if active&&len(candidates)>importBatchSize {
  groups:=(len(candidates)+importBatchSize-1)/importBatchSize
  start=int(now.Unix()/600%int64(groups))*importBatchSize
 }
 batch:=candidates[start:min(start+importBatchSize,len(candidates))]
 ids:=make([]string,len(batch));for i,x:=range batch{ids[i]=x.ID}
 h:=stremio.HistoryAccount{API:rt.Account}
 records,err:=h.Get(ctx,ids);if err!=nil{return report}
 known:=map[string]*stremio.HistoryRecord{}
 for i:=range records{known[records[i].ID]=&records[i]}
 for _,x:=range batch {
  if active&&report.Updated>=maxImportWrites{break}
  if d,ok:=ctx.Deadline();ok&&time.Until(d)<12*time.Second{break}
  report.Checked++
  result:=importResult{Title:x.Title,VideoID:x.Import.VideoID}
  old:=known[x.ID]
  meta,err:=(stremio.MetadataClient{}).Fetch(ctx,x.Kind,x.ID)
  if err!=nil{report.Skipped++;result.Status="Metadata unavailable";report.Details=append(report.Details,result);continue}
  result.Title=meta.Name
  plan,err:=stremio.PlanContinueImport(old,meta,x.Import,now,true)
  if err!=nil{report.Skipped++;result.Status=err.Error();report.Details=append(report.Details,result);continue}
  report.Eligible++;result.OffsetMS=plan.OffsetMS;result.Status="Eligible"
  if !active{report.Details=append(report.Details,result);continue}
  // A 90-day encrypted backup serves as a one-shot guard against duplicate
  // writes. New temporary records have an explicit absent snapshot.
  raw,err:=json.Marshal(struct{Before map[string]json.RawMessage; WasAbsent bool; Source stremio.ContinueImport; At time.Time}{plan.Snapshot,old==nil,x.Import,now})
  if err!=nil{report.Failed++;continue}
  enc,err:=c.seal(raw);if err!=nil{report.Failed++;continue}
  res,err:=rt.Store.Do(ctx,"SET",importBackupKey(c,x),enc,"NX","EX",7776000)
  if err!=nil{report.Failed++;continue};if string(res)!="\"OK\""{report.Skipped++;continue}
  latest,err:=h.GetOne(ctx,x.ID)
  if err!=nil||!stremio.SameHistorySnapshot(old,latest){report.Skipped++;continue}
  // Re-evaluate after backup and reread. Stremio has no conditional write API.
  fresh,err:=stremio.PlanContinueImport(latest,meta,x.Import,now,true)
  if err!=nil||fresh.OffsetMS!=plan.OffsetMS||fresh.DurationMS!=plan.DurationMS{report.Skipped++;continue}
  if err=h.Put(ctx,fresh.Item);err!=nil{report.Failed++;break}
  after,err:=h.GetOne(ctx,x.ID)
  if err!=nil||!stremio.VerifyContinueImport(latest,after,fresh){report.Failed++;break}
  report.Updated++;result.Status="Verified import";report.Details=append(report.Details,result)
 }
 report.Result="ok";if report.Failed>0{report.Result="partial_failure"}
 return report
}

func TraktPlaybackTickHandler(w http.ResponseWriter,r *http.Request){
 w.Header().Set("Cache-Control","no-store");w.Header().Set("Content-Type","application/json")
 if r.Method!=http.MethodPost{w.WriteHeader(405);return}
 b,e:=io.ReadAll(http.MaxBytesReader(w,r.Body,2048));if e!=nil{w.WriteHeader(400);return}
 if !validCuratorSignature(r.Header.Get("Upstash-Signature"),b,time.Now(),playbackDestination,os.Getenv("QSTASH_CURRENT_SIGNING_KEY"),os.Getenv("QSTASH_NEXT_SIGNING_KEY")){w.WriteHeader(401);return}
 var input struct{Mode string `json:"mode"`}
 if json.Unmarshal(b,&input)!=nil||(input.Mode!="preview"&&input.Mode!="active"){w.WriteHeader(400);return}
 rt:=runtimeFromEnv();c,ok:=traktFromEnv(rt);if !ok{w.WriteHeader(503);return}
 ctx,cancel:=context.WithTimeout(r.Context(),52*time.Second);defer cancel()
 report:=c.continueTick(ctx,rt,input.Mode,time.Now().UTC())
 // No title, source activity, URLs or secrets in scheduler output or logs.
 if report.Result=="unavailable"{w.WriteHeader(503)}
 _=json.NewEncoder(w).Encode(report)
}

func (c traktConfig) privateContinuePreview(w http.ResponseWriter,ctx context.Context){
 report:=c.continueTick(ctx,runtimeFromEnv(),"preview",time.Now().UTC())
 w.Header().Set("Content-Type","text/html; charset=utf-8")
 fmt.Fprintf(w,`<!doctype html><html lang="en"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Continue Watching preview</title><h1>Cross-platform Continue Watching preview</h1><p>Result: %s. %d candidates, %d checked, %d eligible. No playback changes made.</p><ul>`,html.EscapeString(report.Result),report.Candidates,report.Checked,report.Eligible)
 for _,x:=range report.Details{
  title:=x.Title;if title==""{title=x.VideoID}
  fmt.Fprintf(w,"<li>%s (%s): %s",html.EscapeString(title),html.EscapeString(x.VideoID),html.EscapeString(x.Status))
  if x.OffsetMS>0{fmt.Fprintf(w,"; proposed position %d:%02d",x.OffsetMS/60000,(x.OffsetMS/1000)%60)}
  fmt.Fprint(w,"</li>")
 }
 fmt.Fprint(w,"</ul><p>Stremio takes precedence. Recent Trakt completion may suggest a next episode; watched flags are not modified. No service-origin guarantee. An estimated runtime may differ between editions.</p></html>")
}
