package server

import (
 "encoding/json"
 "testing"
 "time"
)

func TestNormalizeTraktPlayback(t *testing.T) {
 now := time.Date(2027,1,2,12,0,0,0,time.UTC)
 var items []traktPlaybackItem
 raw := `[
 {"type":"movie","progress":25,"paused_at":"2027-01-02T09:00:00Z","movie":{"title":"Example film","runtime":100,"ids":{"imdb":"tt1234567"}}},
 {"type":"episode","progress":40,"paused_at":"2027-01-02T10:00:00Z","show":{"title":"Example show","ids":{"imdb":"tt7654321"}},"episode":{"season":2,"number":3,"runtime":50}},
 {"type":"episode","progress":5,"paused_at":"2027-01-02T08:00:00Z","show":{"ids":{"imdb":"tt7654321"}},"episode":{"season":2,"number":3}},
 {"type":"episode","progress":60,"paused_at":"2027-01-02T11:00:00Z","show":{"ids":{"imdb":"tt7654321"}},"episode":{"season":2,"number":4}},
 {"type":"movie","progress":100,"paused_at":"2027-01-02T11:00:00Z","movie":{"ids":{"imdb":"tt2222222"}}},
 {"type":"movie","progress":0,"paused_at":"2027-01-02T11:00:00Z","movie":{"ids":{"imdb":"tt3333333"}}},
 {"type":"episode","progress":30,"paused_at":"2027-01-02T11:00:00Z","show":{"ids":{"imdb":"tt4444444"}},"episode":{"season":0,"number":1}},
 {"type":"movie","progress":30,"paused_at":"2027-01-02T11:00:00Z","movie":{"ids":{"imdb":null}}},
 {"type":"movie","progress":30,"paused_at":"2027-01-03T11:00:00Z","movie":{"ids":{"imdb":"tt5555555"}}},
 {"type":"movie","progress":30,"paused_at":"2026-01-02T11:00:00Z","movie":{"ids":{"imdb":"tt6666666"}}}
 ]`
 if err := json.Unmarshal([]byte(raw),&items); err != nil { t.Fatal(err) }
 got := normalizeTraktPlayback(items,now)
 if len(got)!=3 { t.Fatalf("expected three valid unique items, got %d",len(got)) }
 if got[0].VideoID!="tt7654321:2:4" || got[0].ApproxSeconds!=0 { t.Fatal("unknown runtime or episode mapping incorrect") }
 if got[1].VideoID!="tt7654321:2:3" || got[1].Percent!=40 || got[1].ApproxSeconds!=1200 { t.Fatal("latest episode mapping incorrect") }
 if got[2].VideoID!="tt1234567" || got[2].Kind!="movie" || got[2].ApproxSeconds!=1500 { t.Fatal("movie mapping incorrect") }
}
