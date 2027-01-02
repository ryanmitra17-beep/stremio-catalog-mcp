package server

import (
 "net/http/httptest"
 "net/url"
 "strings"
 "testing"
)

func TestTraktConsentPage(t *testing.T) {
 w:=httptest.NewRecorder()
 writeTraktConsentPage(w,url.Values{"state":{"example-state"},"client_id":{"public-test"},"redirect_uri":{traktCallback}})
 body:=w.Body.String()
 if w.Code!=200 || w.Header().Get("Location")!="" || !strings.Contains(body,"Continue to Trakt authorization") {
  t.Fatal("OAuth setup must return an explicit consent link instead of a redirect")
 }
 if !strings.Contains(body,`href="https://auth.trakt.tv/oauth/authorize?`) || !strings.Contains(body,"&amp;") || !strings.Contains(body,"state=example-state") {
  t.Fatal("OAuth URL missing or not safely escaped")
 }
 if strings.Contains(body,"<form") || strings.Contains(body,"password") && strings.Contains(body,"name=") {
  t.Fatal("consent page must not forward the setup password")
 }
}
