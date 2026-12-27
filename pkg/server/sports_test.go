package server

import (
 "crypto/hmac"
 "crypto/sha256"
 "encoding/base64"
 "encoding/json"
 "fmt"
 "reflect"
 "testing"
 "time"
 "github.com/amxv/stremio-catalog-mcp/pkg/stremio"
)

func TestSportsMovePreservesDescriptors(t *testing.T) {
 d:=func(id string)stremio.Descriptor{return stremio.Descriptor{Manifest:json.RawMessage(fmt.Sprintf(`{"id":%q}`,id)),TransportURL:"https://example.invalid/"+id}}
 base:=[]stremio.Descriptor{d(sportsXperience),d(sportsTrakt),d("test.other"),d(sportsAddon)}
 promoted,e:=sportsMove(base,true); if e!=nil||sportsID(promoted[0])!=sportsAddon {t.Fatal("promotion failed",e)}
 restored,e:=sportsMove(promoted,false); if e!=nil||!reflect.DeepEqual(base,restored)||orderHash(base)!=orderHash(restored){t.Fatal("restoration changed data",e)}
 if _,e=sportsMove([]stremio.Descriptor{base[0],base[3],base[1],base[2]},true);e==nil {t.Fatal("manual layout not protected")}
 if _,e=sportsMove(append(base,base[3]),true);e==nil {t.Fatal("duplicate sports addon accepted")}
}
func TestSportsMatchWindow(t *testing.T){now:=time.Date(2026,12,26,16,0,0,0,time.UTC); scheduled:=sportsMatch{ID:"one",Team:"Manchester United",Start:now.Add(30*time.Minute),State:"scheduled"}; if len(activeSports(now,[]sportsMatch{scheduled}))!=1{t.Fatal("30-minute window")};scheduled.Start=now.Add(31*time.Minute);if len(activeSports(now,[]sportsMatch{scheduled}))!=0{t.Fatal("early promotion")};scheduled.State="live";if len(activeSports(now,[]sportsMatch{scheduled,scheduled}))!=1{t.Fatal("live or dedupe")};scheduled.State="ended";if len(activeSports(now,[]sportsMatch{scheduled}))!=0{t.Fatal("ended")}; if cricketTeam("India Women")!=""||cricketTeam("India A")!=""||cricketTeam("Royal Challengers Bangalore")==""{t.Fatal("team boundaries")}}
func TestSportsSignature(t *testing.T){ now:=time.Date(2026,12,26,16,0,0,0,time.UTC);key:="example-test-key-do-not-use";body:=[]byte("{}"); enc:=base64.RawURLEncoding.EncodeToString; sum:=sha256.Sum256(body); payload,_:=json.Marshal(map[string]any{"iss":"Upstash","sub":sportsDestination,"exp":now.Add(5*time.Minute).Unix(),"nbf":now.Unix(),"iat":now.Unix(),"body":enc(sum[:])}); unsigned:=enc([]byte(`{"alg":"HS256"}`))+"."+enc(payload);mac:=hmac.New(sha256.New,[]byte(key));mac.Write([]byte(unsigned));jwt:=unsigned+"."+enc(mac.Sum(nil));if !validSportsSignature(jwt,body,now,key){t.Fatal("valid signature denied")};if validSportsSignature(jwt,[]byte("different"),now,key)||validSportsSignature(jwt,body,now.Add(time.Hour),key)||validSportsSignature(jwt,body,now,"different-key-1234"){t.Fatal("invalid signature accepted")}}

func TestAdditionalCricketTeams(t *testing.T) {
 cases:=map[string]string{"Australia [AUS]":"Australia men's cricket","New Zealand [NZ]":"New Zealand men's cricket","Australia Women [AUSW]":"","New Zealand A [NZA]":"","Australia U19 [AUS19]":"","New Zealand Women [NZW]":"","India [IND]":"India men's cricket"}
 for input,want:=range cases {if got:=cricketFeedTeam(input);got!=want{t.Errorf("cricketFeedTeam(%q)=%q, want %q",input,got,want)}}
}
