package server

import (
 "context"
 "fmt"
 "math"
 "net/http"
 "sort"
 "time"

 "github.com/amxv/stremio-catalog-mcp/pkg/catalog"
)

// Trakt's playback endpoint provides percentages, not source-file timestamps.
// Runtime, when supplied by Trakt, is only an estimate for a different edition.
type traktPlaybackItem struct {
 Type string `json:"type"`
 Progress float64 `json:"progress"`
 PausedAt time.Time `json:"paused_at"`
 Movie struct {
  Title string `json:"title"`
  Runtime int `json:"runtime"`
  IDs struct { IMDb string `json:"imdb"` } `json:"ids"`
 } `json:"movie"`
 Show struct {
  Title string `json:"title"`
  IDs struct { IMDb string `json:"imdb"` } `json:"ids"`
 } `json:"show"`
 Episode struct {
  Season int `json:"season"`
  Number int `json:"number"`
  Runtime int `json:"runtime"`
 } `json:"episode"`
}

type traktPlayback struct {
 ID, VideoID, Kind, Title string
 Percent float64
 PausedAt time.Time
 ApproxSeconds int
 EstimatedDurationMS int64
}

func normalizeTraktPlayback(items []traktPlaybackItem, now time.Time) []traktPlayback {
 latest := map[string]traktPlayback{}
 for _, item := range items {
  if math.IsNaN(item.Progress) || math.IsInf(item.Progress, 0) || item.Progress < 1 || item.Progress >= 100 ||
   item.PausedAt.IsZero() || item.PausedAt.After(now.Add(5*time.Minute)) || item.PausedAt.Before(now.AddDate(0,-6,0)) {
   continue
  }
  p := traktPlayback{Percent:item.Progress, PausedAt:item.PausedAt}
  runtime := 0
  switch item.Type {
  case "movie":
   p.ID, p.VideoID, p.Kind, p.Title = item.Movie.IDs.IMDb, item.Movie.IDs.IMDb, "movie", item.Movie.Title
   runtime = item.Movie.Runtime
  case "episode":
   if item.Episode.Season <= 0 || item.Episode.Season > 999 || item.Episode.Number <= 0 || item.Episode.Number > 9999 {
    continue
   }
   p.ID, p.Kind, p.Title = item.Show.IDs.IMDb, "series", item.Show.Title
   p.VideoID = fmt.Sprintf("%s:%d:%d",p.ID,item.Episode.Season,item.Episode.Number)
   runtime = item.Episode.Runtime
  default:
   continue
  }
  if !catalog.ValidIMDbID(p.ID) {
   continue
  }
  if runtime > 0 && runtime <= 600 {
   p.ApproxSeconds = int(math.Round(float64(runtime)*60*p.Percent/100))
   p.EstimatedDurationMS = int64(runtime)*60000
  }
  previous, exists := latest[p.VideoID]
  if !exists || p.PausedAt.After(previous.PausedAt) {
   latest[p.VideoID] = p
  }
 }
 out := make([]traktPlayback,0,len(latest))
 for _, p := range latest { out = append(out,p) }
 sort.Slice(out,func(i,j int) bool {
  if out[i].PausedAt.Equal(out[j].PausedAt) { return out[i].VideoID < out[j].VideoID }
  return out[i].PausedAt.After(out[j].PausedAt)
 })
 return out
}

func (c traktConfig) playback(ctx context.Context, now time.Time) ([]traktPlayback,error) {
 access,err := c.access(ctx)
 if err != nil { return nil,err }
 var items []traktPlaybackItem
 if err = c.request(ctx,"GET","https://api.trakt.tv/sync/playback?extended=full",access,nil,&items); err != nil {
  return nil,err
 }
 return normalizeTraktPlayback(items,now),nil
}

// Only available via the authenticated private setup form. Never modifies
// Stremio library state or sends Trakt scrobble events.
func (c traktConfig) previewPlayback(w http.ResponseWriter,ctx context.Context) {
 items,err := c.playback(ctx,time.Now().UTC())
 if err != nil { http.Error(w,"Trakt paused playback unavailable",503);return }
 w.Header().Set("Content-Type","text/plain; charset=utf-8")
 fmt.Fprintln(w,"Partial playback preview — no watch state has been modified.")
 if len(items)==0 {
  fmt.Fprintln(w,"No recent paused movies or regular episodes with confirmed IMDb IDs.")
  return
 }
 for _,p := range items[:min(20,len(items))] {
  fmt.Fprintf(w,"%s (%s) — %.1f%% paused %s",p.Title,p.VideoID,p.Percent,p.PausedAt.UTC().Format(time.RFC3339))
  if p.ApproxSeconds>0 { fmt.Fprintf(w," — estimated position %d:%02d",p.ApproxSeconds/60,p.ApproxSeconds%60) }
  fmt.Fprintln(w)
 }
 fmt.Fprintln(w,"Exact seek and provider origin not verified. No automatic resume or Home row has been enabled.")
}
