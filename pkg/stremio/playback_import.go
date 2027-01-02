package stremio

import (
 "encoding/json"
 "errors"
 "math"
 "time"
)

// PlaybackImportPlan only prepares an existing library record for an explicit
// import. No account API write occurs here. Snapshot contains private data.
type PlaybackImportPlan struct {
 Snapshot map[string]json.RawMessage
 Item map[string]json.RawMessage
 OffsetMS, DurationMS int64
 VideoID string
}

func PlanExistingEpisodePlayback(r *HistoryRecord, meta MediaMetadata, videoID string, percent float64, estimatedDurationMS int64, pausedAt, now time.Time) (PlaybackImportPlan,error) {
 var p PlaybackImportPlan
 if r==nil { return p,errors.New("title has no Stremio library record; add it to Library without starting playback, then preview again") }
 if r.ID!=meta.ID || r.Type!="series" || meta.Type!="series" || r.raw==nil {
  return p,errors.New("Stremio record or metadata does not match the series")
 }
 if math.IsNaN(percent)||math.IsInf(percent,0)||percent<1||percent>=80||pausedAt.IsZero()||pausedAt.After(now.Add(5*time.Minute)) {
  return p,errors.New("no eligible paused progress")
 }
 if IsClearedHistoryItem(*r) { return p,errors.New("this title was cleared in Stremio; refusing to restore it") }
 ids:=make([]string,len(meta.Episodes)); target:=-1
 for i,ep:=range meta.Episodes {
  ids[i]=ep.ID
  if ep.ID==videoID && ep.Season>0 && ep.Number>0 {
   if target!=-1 { return p,errors.New("ambiguous episode metadata") }
   target=i
  }
 }
 if target<0 { return p,errors.New("episode not verified by Stremio metadata") }
 if r.State.Watched!="" {
  flags,err:=decodeWatchedEpisodes(r.State.Watched,ids)
  if err!=nil { return p,errors.New("existing watched markers cannot be verified") }
  if flags[target] { return p,errors.New("episode is already marked watched in Stremio") }
 }
 if r.State.TimeOffset<0 || r.State.Duration<0 {return p,errors.New("existing playback values are invalid")}
 if r.State.TimeOffset>0 && r.State.VideoID!=videoID {
  return p,errors.New("another episode already has playback progress; refusing to overwrite it")
 }
 if r.State.LastWatched!="" {
  t,err:=time.Parse(time.RFC3339Nano,r.State.LastWatched)
  if err!=nil||!t.Before(pausedAt) {return p,errors.New("Stremio playback is newer or its date is unverifiable")}
 }
 if hasWatchActivity(*r) && r.Modified!="" {
  t,err:=time.Parse(time.RFC3339Nano,r.Modified)
  if err!=nil||!t.Before(pausedAt) {return p,errors.New("Stremio history was modified after the pause or its date is unverifiable")}
 }
 duration:=estimatedDurationMS
 if r.State.VideoID==videoID && r.State.Duration>0 {
  duration=r.State.Duration
 }
 if duration<60_000||duration>36_000_000 {return p,errors.New("episode duration is unavailable or invalid")}
 offset:=int64(math.Round(float64(duration)*percent/100))
 if r.State.TimeOffset>=offset {return p,errors.New("Stremio already has equal or greater progress")}
 item,err:=copyAndPatchHistoryRecord(r,meta,now,map[string]any{
  "video_id":videoID,"timeOffset":offset,"duration":duration,"lastWatched":pausedAt.UTC().Format(time.RFC3339Nano),
 })
 if err!=nil{return p,err}
 return PlaybackImportPlan{Snapshot:r.raw,Item:item,OffsetMS:offset,DurationMS:duration,VideoID:videoID},nil
}
