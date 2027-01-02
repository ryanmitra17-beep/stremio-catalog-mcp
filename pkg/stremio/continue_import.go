package stremio

import (
 "encoding/json"
 "errors"
 "math"
 "reflect"
 "time"
)

// ContinueImport describes a Trakt-owned movie or episode position. A next
// episode starts at one millisecond, matching Stremio's native advance action.
type ContinueImport struct {
 VideoID string
 Percent float64
 DurationMS int64
 SourceAt time.Time
 Next bool
}

func PlanContinueImport(r *HistoryRecord, meta MediaMetadata, in ContinueImport, now time.Time, allowTemporary bool) (PlaybackImportPlan,error) {
 var p PlaybackImportPlan
 if meta.Type!="movie"&&meta.Type!="series" {return p,errors.New("unsupported media type")}
 if in.SourceAt.IsZero()||in.SourceAt.After(now.Add(5*time.Minute))||in.SourceAt.Before(now.AddDate(0,-6,0)){return p,errors.New("source timestamp invalid or stale")}
 if !in.Next && (math.IsNaN(in.Percent)||math.IsInf(in.Percent,0)||in.Percent<1||in.Percent>=80){return p,errors.New("not an eligible paused position")}
 if in.Next && meta.Type!="series" {return p,errors.New("next episode requires series")}
 if r==nil&&!allowTemporary{return p,errors.New("title not in Stremio library")}
 if r!=nil&&(r.ID!=meta.ID||r.Type!=meta.Type||r.raw==nil){return p,errors.New("record mismatch")}
 if r!=nil&&IsClearedHistoryItem(*r){return p,errors.New("cleared Stremio title")}
 if r!=nil&&r.Removed&&!r.Temp{return p,errors.New("removed Stremio title")}
 ids:=make([]string,len(meta.Episodes));target,current:=-1,-1
 if meta.Type=="series" {
  for i,ep:=range meta.Episodes {
   ids[i]=ep.ID
   if ep.ID==in.VideoID&&ep.Season>0&&ep.Number>0 {
    target=i
    release,err:=parseEpisodeRelease(ep.Released)
    if err!=nil||release.After(now){return p,errors.New("episode release not verified")}
   }
   if r!=nil&&ep.ID==r.State.VideoID{current=i}
  }
  if target<0{return p,errors.New("episode identity not verified")}
  if r!=nil {
   if r.State.VideoID!=""&&current<0{return p,errors.New("unrecognized local episode pointer")}
   if current>target{return p,errors.New("Stremio episode ahead")}
   if r.State.Watched!=""{
    flags,err:=decodeWatchedEpisodes(r.State.Watched,ids)
    if err!=nil{return p,errors.New("local watched markers unverifiable")}
    for i:=target;i<len(flags);i++{if flags[i]&&meta.Episodes[i].Season>0{return p,errors.New("Stremio watched episode ahead or equal")}}
   }
  }
 } else {
  if in.VideoID!=meta.ID{return p,errors.New("movie identity mismatch")}
  if r!=nil&&r.State.VideoID!=""&&r.State.VideoID!=meta.ID{return p,errors.New("unrecognized local movie pointer")}
  if r!=nil&&(r.State.TimesWatched>0||r.State.FlaggedWatched>0){return p,errors.New("Stremio movie already watched")}
 }
 same:=r!=nil&&(r.State.VideoID==in.VideoID || (meta.Type=="movie"&&r.State.VideoID==""))
 if r!=nil {
  if r.State.TimeOffset<0||r.State.Duration<0{return p,errors.New("local progress malformed")}
  if r.State.LastWatched!="" {
   t,e:=time.Parse(time.RFC3339Nano,r.State.LastWatched)
   if e!=nil||!t.Before(in.SourceAt){return p,errors.New("Stremio playback newer or date unknown")}
   if t.After(now.Add(-10*time.Minute)){return p,errors.New("recent local playback; wait to avoid racing an active player")}
  }
  if hasWatchActivity(*r) {
   t,e:=time.Parse(time.RFC3339Nano,r.Modified)
   if e!=nil||!t.Before(in.SourceAt){return p,errors.New("Stremio record newer or date unknown")}
  }
  if same&&r.State.TimeOffset>0 {
   if in.Next||r.State.Duration<=0||float64(r.State.TimeOffset)*100/float64(r.State.Duration)>=in.Percent{return p,errors.New("Stremio playback ahead or equal")}
  }
  if !same&&r.State.TimeOffset>0&&current<0{return p,errors.New("unknown local playback pointer")}
 }
 duration:=in.DurationMS
 if same&&r.State.Duration>0{duration=r.State.Duration}
 offset:=int64(1)
 if !in.Next {
  if duration<60000||duration>36000000{return p,errors.New("runtime unknown or invalid")}
  offset=int64(math.Round(float64(duration)*in.Percent/100))
 } else {
  // Different episode; duration will be set by the actual player.
  duration=0
 }
 updates:=map[string]any{"video_id":in.VideoID,"timeOffset":offset,"duration":duration,"lastWatched":in.SourceAt.UTC().Format(time.RFC3339Nano)}
 if r==nil {
  // Stremio Core's temporary library item needs all non-optional state fields.
  updates["timeWatched"]=0;updates["overallTimeWatched"]=0;updates["timesWatched"]=0;updates["flaggedWatched"]=0
 }else if !same {
  // Mirror Core's advance action while retaining aggregate time and watched bits.
  var state map[string]json.RawMessage
  if json.Unmarshal(r.raw["state"],&state)!=nil{return p,errors.New("local playback state unavailable")}
  var overall,watched uint64
  if v:=state["overallTimeWatched"];len(v)>0&&json.Unmarshal(v,&overall)!=nil{return p,errors.New("local total time invalid")}
  if v:=state["timeWatched"];len(v)>0&&json.Unmarshal(v,&watched)!=nil{return p,errors.New("local watch time invalid")}
  if ^uint64(0)-overall<watched{return p,errors.New("local watch time overflow")}
  updates["overallTimeWatched"]=overall+watched;updates["timeWatched"]=0;updates["flaggedWatched"]=0
 }
 item,e:=copyAndPatchHistoryRecord(r,meta,now,updates)
 if e!=nil{return p,e}
 return PlaybackImportPlan{Snapshot:rawHistoryRecord(r),Item:item,OffsetMS:offset,DurationMS:duration,VideoID:in.VideoID},nil
}

// Verify the intended position and retained watched markers without exposing the raw snapshot.
func VerifyContinueImport(before,after *HistoryRecord,p PlaybackImportPlan) bool {
 if after==nil||after.State.VideoID!=p.VideoID||after.State.TimeOffset!=p.OffsetMS||after.State.Duration!=p.DurationMS{return false}
 if before==nil{return after.Removed&&after.Temp&&after.State.Watched==""&&after.State.TimesWatched==0}
 return before.State.Watched==after.State.Watched&&before.State.TimesWatched==after.State.TimesWatched&&before.Removed==after.Removed&&before.Temp==after.Temp
}
func SameHistorySnapshot(a,b *HistoryRecord) bool {return reflect.DeepEqual(rawHistoryRecord(a),rawHistoryRecord(b))}
