package server

import (
 "encoding/json"
 "fmt"
 "testing"
 "time"
)

func TestTraktTokenEncryption(t *testing.T) {
 c:=traktConfig{clientID:"test-client",setupKey:"test-key-only-not-a-real-credential-1234567890"}
 plain:=[]byte(`{"access_token":"example","refresh_token":"example-refresh"}`)
 encrypted,e:=c.seal(plain);if e!=nil{t.Fatal(e)}
 decoded,e:=c.open(encrypted);if e!=nil||string(decoded)!=string(plain){t.Fatal("round trip failed")}
 if encrypted==string(plain){t.Fatal("plaintext leakage")}
 c.clientID="different-client"
 if _,e=c.open(encrypted);e==nil{t.Fatal("ciphertext accepted for wrong client")}
 c.clientID="test-client";c.setupKey+="different"
 if _,e=c.open(encrypted);e==nil{t.Fatal("ciphertext accepted for wrong key")}
}
func TestNormalizeTraktWatched(t *testing.T) {
 var movies,shows []traktWatchedItem
 if e:=json.Unmarshal([]byte(`[{"last_watched_at":"2026-12-31T12:00:00Z","movie":{"ids":{"imdb":"tt1234567"}}},{"last_watched_at":"2026-12-31T12:00:00Z","movie":{"ids":{"imdb":null}}}]`),&movies);e!=nil{t.Fatal(e)}
 if e:=json.Unmarshal([]byte(`[{"last_watched_at":"2027-01-01T12:00:00Z","show":{"ids":{"imdb":"tt7654321"}}},{"show":{"ids":{"imdb":"tt2222222"}}}]`),&shows);e!=nil{t.Fatal(e)}
 r:=normalizeTraktWatched(movies,shows)
 if len(r)!=2||r[0].Kind!="movie"||r[0].ID!="tt1234567"||r[1].Kind!="series"||r[1].ID!="tt7654321"||!r[1].At.After(r[0].At)||r[0].At.Equal(time.Time{}){t.Fatal("incorrect watched normalization")}
}

func TestTraktRejectMalformedCiphertext(t *testing.T) {
 c := traktConfig{clientID: "test-client", setupKey: "test-key-only-not-a-real-credential-1234567890"}
 for _, invalid := range []string{"", "!", "AA", "YWJjZGVmZ2hpamts"} {
  if _, err := c.open(invalid); err == nil {
   t.Fatalf("malformed ciphertext accepted")
  }
 }
}

func TestNormalizeTraktWatchlist(t *testing.T) {
 var items []traktWatchlistItem
 if e:=json.Unmarshal([]byte(`[
 {"type":"movie","listed_at":"2027-01-01T12:00:00Z","movie":{"ids":{"imdb":"tt1234567"}},"notes":"private"},
 {"type":"episode","listed_at":"2027-01-02T12:00:00Z","show":{"ids":{"imdb":"tt7654321"}},"episode":{"ids":{"imdb":"tt9999999"}}},
 {"type":"show","listed_at":"2027-01-01T12:00:00Z","show":{"ids":{"imdb":"tt7654321"}}},
 {"type":"season","listed_at":"2027-01-02T12:00:00Z","show":{"ids":{"imdb":"tt1111111"}}},
 {"type":"movie","listed_at":"2027-01-02T12:00:00Z","movie":{"ids":{"imdb":null}}},
 {"type":"movie","movie":{"ids":{"imdb":"tt2222222"}}}
 ]`),&items);e!=nil{t.Fatal(e)}
 r:=normalizeTraktWatchlist(items)
 if len(r)!=3||r[0].ID!="tt1111111"||r[1].ID!="tt7654321"||r[1].Kind!="series"||r[2].Kind!="movie"{t.Fatalf("unexpected normalized watchlist: %+v",r)}
}
func TestWatchlistSeedLimitsAndHistoryPrecedence(t *testing.T){
 now:=time.Date(2027,1,2,12,0,0,0,time.UTC)
 watches:=[]recommendationSignal{};interests:=[]traktWatch{}
 for i:=0;i<12;i++{
  kind:="movie";if i%2==1{kind="series"}
  watches=append(watches,recommendationSignal{ID:fmt.Sprintf("tt%07d",100+i),Kind:kind,Weight:0.8,At:now.Add(-time.Duration(i)*time.Hour)})
 }
 for i:=0;i<10;i++{
  kind:="movie";if i%2==1{kind="series"}
  interests=append(interests,traktWatch{fmt.Sprintf("tt%07d",200+i),kind,now.Add(-time.Duration(i)*time.Hour)})
 }
 interests=append(interests,traktWatch{watches[0].ID,"movie",now.Add(time.Hour)})
 chosen:=chooseRecommendationSignals(watches,interests,now)
 if len(chosen)!=12{t.Fatalf("want twelve, got %d",len(chosen))}
 watched,listed:=0,0;seen:=map[string]bool{};byKind:=map[string]int{};liKind:=map[string]int{}
 for _,x:=range chosen{
  if seen[x.ID]{t.Fatal("duplicate seed")};seen[x.ID]=true;byKind[x.Kind]++
  if x.Watchlist{listed++;liKind[x.Kind]++;if x.ID==watches[0].ID||x.Weight>0.301{t.Fatal("watchlist overwrote viewing or exceeded weight")}}else{watched++}
 }
 if watched!=8||listed!=4||liKind["movie"]!=2||liKind["series"]!=2||byKind["movie"]>7||byKind["series"]>7{t.Fatalf("wrong seed mix: %d %d",watched,listed)}
 fallback:=chooseRecommendationSignals(watches,nil,now);if len(fallback)!=12{t.Fatal("empty watchlist changed original seed capacity")}
 for _,x:=range fallback{if x.Watchlist{t.Fatal("phantom watchlist seed")}}
}
