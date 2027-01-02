package server

import (
 "encoding/json"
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
