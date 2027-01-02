package server

import (
 "bytes"
 "context"
 "crypto/aes"
 "crypto/cipher"
 "crypto/rand"
 "crypto/sha256"
 "crypto/subtle"
 "encoding/base64"
 "encoding/json"
 "errors"
 "html"
 "io"
 "net/http"
 "net/url"
 "os"
 "sort"
 "fmt"
 "strings"
 "time"

 "github.com/amxv/stremio-catalog-mcp/pkg/catalog"
)

const traktCallback = "https://stremio-curator-backend.vercel.app/trakt/callback"
const traktCookie = "__Host-trakt-state"
var traktHTTP = &http.Client{Timeout: 8*time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {return errors.New("redirect rejected")}}

type traktConfig struct{ clientID, setupKey, expectedUser string; store *catalog.RedisStore }
type traktTokens struct {
 Access string `json:"access_token"`
 Refresh string `json:"refresh_token"`
 ExpiresIn int64 `json:"expires_in"`
 CreatedAt int64 `json:"created_at"`
}
func traktFromEnv(rt Runtime) (traktConfig,bool) {
 c:=traktConfig{strings.TrimSpace(os.Getenv("TRAKT_CLIENT_ID")),strings.TrimSpace(os.Getenv("TRAKT_SETUP_KEY")),strings.TrimSpace(os.Getenv("TRAKT_EXPECTED_USERNAME")),rt.Store}
 return c, bridgeMode() && c.clientID!="" && len(c.setupKey)>=43 && c.expectedUser!="" && c.store!=nil
}
func traktRandom() (string,error) {b:=make([]byte,32);_,e:=rand.Read(b);return base64.RawURLEncoding.EncodeToString(b),e}
func (c traktConfig) key(suffix string) string {return c.store.Key+":trakt-v1:"+suffix}
func (c traktConfig) tokenStore() *catalog.RedisStore {return &catalog.RedisStore{URL:c.store.URL,Token:c.store.Token,Key:c.key("tokens"),Client:c.store.Client}}
func (c traktConfig) aead() (cipher.AEAD,error) {
 k:=sha256.Sum256([]byte("stremio-trakt-tokens-v1\x00"+c.setupKey))
 b,e:=aes.NewCipher(k[:]);if e!=nil{return nil,e};return cipher.NewGCM(b)
}
func (c traktConfig) seal(raw []byte) (string,error) {
 a,e:=c.aead();if e!=nil{return "",e};n:=make([]byte,a.NonceSize());if _,e=rand.Read(n);e!=nil{return "",e}
 return base64.RawURLEncoding.EncodeToString(a.Seal(n,n,raw,[]byte(c.clientID))),nil
}
func (c traktConfig) open(s string) ([]byte,error) {
 a,e:=c.aead();if e!=nil{return nil,e};b,e:=base64.RawURLEncoding.DecodeString(s);if e!=nil||len(b)<a.NonceSize(){return nil,errors.New("invalid encrypted data")}
 return a.Open(nil,b[:a.NonceSize()],b[a.NonceSize():],[]byte(c.clientID))
}
func (c traktConfig) request(ctx context.Context, method, endpoint, access string, body any, dest any) error {
 var r io.Reader
 if body!=nil {b,e:=json.Marshal(body);if e!=nil{return errors.New("invalid request")};r=bytes.NewReader(b)}
 req,e:=http.NewRequestWithContext(ctx,method,endpoint,r);if e!=nil{return errors.New("invalid request")}
 req.Header.Set("Accept","application/json");req.Header.Set("Content-Type","application/json")
 req.Header.Set("trakt-api-key",c.clientID);req.Header.Set("trakt-api-version","2")
 if access!=""{req.Header.Set("Authorization","Bearer "+access)}
 resp,e:=traktHTTP.Do(req);if e!=nil{return errors.New("Trakt request failed")};defer resp.Body.Close()
 if resp.StatusCode!=http.StatusOK{return errors.New("Trakt request rejected")}
 if json.NewDecoder(io.LimitReader(resp.Body,8<<20)).Decode(dest)!=nil{return errors.New("invalid Trakt response")}
 return nil
}
func (c traktConfig) exchange(ctx context.Context, params map[string]string) (traktTokens,error) {
 params["client_id"]=c.clientID
 var t traktTokens
 e:=c.request(ctx,"POST","https://auth.trakt.tv/oauth/token","",params,&t)
 if e!=nil||t.Access==""||t.Refresh==""||t.ExpiresIn<=0{return traktTokens{},errors.New("token exchange failed")}
 if t.CreatedAt<=0{t.CreatedAt=time.Now().Unix()}
 return t,nil
}
func (c traktConfig) matchUser(ctx context.Context, access string) bool {
 var s struct{User struct{Username string `json:"username"`; IDs struct{Slug string `json:"slug"`} `json:"ids"`} `json:"user"`}
 return c.request(ctx,"GET","https://api.trakt.tv/users/settings",access,nil,&s)==nil &&
 (strings.EqualFold(s.User.Username,c.expectedUser)||strings.EqualFold(s.User.IDs.Slug,c.expectedUser))
}
func (c traktConfig) save(ctx context.Context, previous string,t traktTokens) error {
 b,e:=json.Marshal(t);if e!=nil{return e};v,e:=c.seal(b);if e!=nil{return e}
 ok,e:=c.tokenStore().CAS(ctx,previous,v);if e!=nil||!ok{return errors.New("token persistence failed")};return nil
}
// TraktHandler offers a private one-user PKCE connection. No tokens or secrets
// are returned to the browser, written to logs, or sent to the AI provider.
func TraktHandler(w http.ResponseWriter,r *http.Request) {
 w.Header().Set("Cache-Control","no-store");w.Header().Set("Referrer-Policy","no-referrer")
 w.Header().Set("X-Content-Type-Options","nosniff");w.Header().Set("X-Frame-Options","DENY")
 w.Header().Set("Content-Security-Policy","default-src 'none'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
 w.Header().Set("X-Robots-Tag","noindex")
 c,ok:=traktFromEnv(runtimeFromEnv());if !ok{http.NotFound(w,r);return}
 ctx,cancel:=context.WithTimeout(r.Context(),30*time.Second);defer cancel()
 if r.URL.Query().Get("action")=="setup" {
  if r.Method==http.MethodGet{
   w.Header().Set("Content-Type","text/html; charset=utf-8")
   io.WriteString(w,`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Connect Trakt</title><h1>Connect your private Trakt account</h1><p>Private Trakt integration. Preview buttons do not modify viewing history. Enter the private setup key configured in Vercel.</p><form method="post" action="/trakt/setup"><label>Setup key <input name="key" type="password" required autocomplete="off"></label><button name="intent" value="connect">Connect Trakt</button> <button name="intent" value="preview">Preview next episodes</button> <button name="intent" value="playback">Preview paused playback</button> <button name="intent" value="trial-preview">Preview Mentalist import trial</button> <button name="intent" value="auto-preview">Preview automatic Continue Watching</button></form></html>`);return
  }
  if r.Method!=http.MethodPost{w.WriteHeader(405);return}
  r.Body=http.MaxBytesReader(w,r.Body,2048)
  if r.ParseForm()!=nil || subtle.ConstantTimeCompare([]byte(r.PostForm.Get("key")),[]byte(c.setupKey))!=1{http.Error(w,"Unauthorized",401);return}
  if r.PostForm.Get("intent")=="preview"{c.preview(w,ctx);return}
  if r.PostForm.Get("intent")=="playback"{c.previewPlayback(w,ctx);return}
  if r.PostForm.Get("intent")=="auto-preview"{previewCtx,previewCancel:=context.WithTimeout(r.Context(),52*time.Second);defer previewCancel();c.privateContinuePreview(w,previewCtx);return}
  if r.PostForm.Get("intent")=="trial-preview" || r.PostForm.Get("intent")=="trial-apply"{c.mentalistTrial(w,r,ctx);return}
  if r.PostForm.Get("intent")!="connect"{http.Error(w,"Unknown request",400);return}
  old,e:=c.tokenStore().Load(ctx);if e!=nil{http.Error(w,"Setup unavailable",503);return};if old!=""{http.Error(w,"Already connected; use a controlled reset to reconnect",409);return}
  state,e:=traktRandom();if e!=nil{http.Error(w,"Setup unavailable",503);return};verifier,e:=traktRandom();if e!=nil{http.Error(w,"Setup unavailable",503);return}
  enc,e:=c.seal([]byte(verifier));if e!=nil{http.Error(w,"Setup unavailable",503);return}
  if _,e=c.store.Do(ctx,"SET",c.key("state:"+state),enc,"EX",600);e!=nil{http.Error(w,"Setup unavailable",503);return}
  http.SetCookie(w,&http.Cookie{Name:traktCookie,Value:state,Path:"/",Secure:true,HttpOnly:true,SameSite:http.SameSiteLaxMode,MaxAge:600})
  hash:=sha256.Sum256([]byte(verifier))
  q:=url.Values{"response_type":{"code"},"client_id":{c.clientID},"redirect_uri":{traktCallback},"state":{state},"code_challenge":{base64.RawURLEncoding.EncodeToString(hash[:])},"code_challenge_method":{"S256"}}
  writeTraktConsentPage(w,q);return
 }
 if r.URL.Query().Get("action")!="callback"||r.Method!=http.MethodGet{http.NotFound(w,r);return}
 state,code:=r.URL.Query().Get("state"),r.URL.Query().Get("code")
 cookie,e:=r.Cookie(traktCookie)
 if e!=nil||len(state)!=43||len(code)==0||len(code)>4096||subtle.ConstantTimeCompare([]byte(cookie.Value),[]byte(state))!=1{http.Error(w,"Invalid or expired authorization",400);return}
 http.SetCookie(w,&http.Cookie{Name:traktCookie,Path:"/",Secure:true,HttpOnly:true,SameSite:http.SameSiteLaxMode,MaxAge:-1})
 raw,e:=c.store.Do(ctx,"GETDEL",c.key("state:"+state));var encrypted string
 if e!=nil||json.Unmarshal(raw,&encrypted)!=nil||encrypted==""{http.Error(w,"Invalid or expired authorization",400);return}
 verifier,e:=c.open(encrypted);if e!=nil{http.Error(w,"Invalid or expired authorization",400);return}
 tok,e:=c.exchange(ctx,map[string]string{"grant_type":"authorization_code","code":code,"redirect_uri":traktCallback,"code_verifier":string(verifier)})
 if e!=nil||!c.matchUser(ctx,tok.Access){http.Error(w,"Authorization failed or wrong account",403);return}
 if c.save(ctx,"",tok)!=nil{http.Error(w,"Connection could not be saved",503);return}
 w.Header().Set("Content-Type","text/plain; charset=utf-8");io.WriteString(w,"Trakt connected. Viewing history will be read for recommendations; no watched episodes have been modified.")
}
func (c traktConfig) access(ctx context.Context) (string,error) {
 store:=c.tokenStore();raw,e:=store.Load(ctx);if e!=nil||raw==""{return "",errors.New("Trakt connection unavailable")}
 b,e:=c.open(raw);var t traktTokens
 if e!=nil||json.Unmarshal(b,&t)!=nil||t.Access==""||t.Refresh==""{return "",errors.New("Trakt connection unavailable")}
 if time.Now().Unix()<t.CreatedAt+t.ExpiresIn-300{return t.Access,nil}
 // Single-use refresh tokens must never be used concurrently.
 lock,e:=traktRandom();if e!=nil{return "",e}
 locked,e:=store.AcquireSyncLock(ctx,lock);if e!=nil||!locked{return "",errors.New("Trakt refresh busy")}
 defer func(){x,cancel:=context.WithTimeout(context.Background(),3*time.Second);defer cancel();_=store.ReleaseSyncLock(x,lock)}()
 latest,e:=store.Load(ctx);if e!=nil||latest!=raw{return "",errors.New("Trakt credentials changed; retry later")}
 updated,e:=c.exchange(ctx,map[string]string{"grant_type":"refresh_token","refresh_token":t.Refresh})
 if e!=nil{return "",errors.New("Trakt refresh failed")}
 if e=c.save(ctx,raw,updated);e!=nil{return "",e}
 return updated.Access,nil
}

type traktWatch struct {ID,Kind string; At time.Time}
type traktWatchedItem struct {
 LastWatched time.Time `json:"last_watched_at"`
 Movie struct{IDs struct{IMDb string `json:"imdb"`} `json:"ids"`} `json:"movie"`
 Show struct{IDs struct{IMDb string `json:"imdb"`} `json:"ids"`} `json:"show"`
}
func normalizeTraktWatched(movies,shows []traktWatchedItem) []traktWatch {
 out:=[]traktWatch{}
 for _,x:=range movies {if catalog.ValidIMDbID(x.Movie.IDs.IMDb)&&!x.LastWatched.IsZero(){out=append(out,traktWatch{x.Movie.IDs.IMDb,"movie",x.LastWatched})}}
 for _,x:=range shows {if catalog.ValidIMDbID(x.Show.IDs.IMDb)&&!x.LastWatched.IsZero(){out=append(out,traktWatch{x.Show.IDs.IMDb,"series",x.LastWatched})}}
 return out
}
func (c traktConfig) watched(ctx context.Context) ([]traktWatch,error) {
 access,e:=c.access(ctx);if e!=nil{return nil,e}
 var movies,shows []traktWatchedItem
 if e=c.request(ctx,"GET","https://api.trakt.tv/sync/watched/movies",access,nil,&movies);e!=nil{return nil,e}
 if e=c.request(ctx,"GET","https://api.trakt.tv/sync/watched/shows?extended=noseasons",access,nil,&shows);e!=nil{return nil,e}
 return normalizeTraktWatched(movies,shows),nil
}

 // Watchlist is an intent signal, not a watched or playback record. The
 // response may include private notes; decode only public media IDs and dates.
 type traktWatchlistItem struct {
  Type string `json:"type"`
  Listed time.Time `json:"listed_at"`
  Movie struct{IDs struct{IMDb string `json:"imdb"`} `json:"ids"`} `json:"movie"`
  Show struct{IDs struct{IMDb string `json:"imdb"`} `json:"ids"`} `json:"show"`
 }
 func normalizeTraktWatchlist(items []traktWatchlistItem) []traktWatch {
  unique:=map[string]traktWatch{}
  for _,x:=range items{
   var id,kind string
   switch x.Type{
   case "movie":id,kind=x.Movie.IDs.IMDb,"movie"
   case "show","season","episode":id,kind=x.Show.IDs.IMDb,"series"
   default:continue
   }
   if !catalog.ValidIMDbID(id)||x.Listed.IsZero(){continue}
   if prev,ok:=unique[id];!ok||x.Listed.After(prev.At){unique[id]=traktWatch{id,kind,x.Listed}}
  }
  out:=make([]traktWatch,0,len(unique));for _,x:=range unique{out=append(out,x)}
  sort.Slice(out,func(i,j int)bool{if out[i].At.Equal(out[j].At){return out[i].ID<out[j].ID};return out[i].At.After(out[j].At)})
  return out
 }
 func (c traktConfig) watchlist(ctx context.Context) ([]traktWatch,error) {
  access,e:=c.access(ctx);if e!=nil{return nil,e}
  const pageSize=250
  var all []traktWatchlistItem
  // Bounded work: at most 500 entries across two pages. No list writes.
  for page:=1;page<=2;page++{
   var items []traktWatchlistItem
   endpoint:=fmt.Sprintf("https://api.trakt.tv/sync/watchlist?page=%d&limit=%d",page,pageSize)
   if e=c.request(ctx,"GET",endpoint,access,nil,&items);e!=nil{return nil,e}
   all=append(all,items...)
   if len(items)<pageSize{break}
  }
  return normalizeTraktWatchlist(all),nil
 }

 // Preview up to five recently watched shows from Trakt's own episode-progress
 // endpoint. This never writes to Trakt or Stremio.
 func (c traktConfig) preview(w http.ResponseWriter,ctx context.Context) {
  access,e:=c.access(ctx);if e!=nil{http.Error(w,"Trakt connection unavailable",503);return}
  var shows []traktWatchedItem
  if c.request(ctx,"GET","https://api.trakt.tv/sync/watched/shows?extended=noseasons",access,nil,&shows)!=nil{http.Error(w,"Trakt history unavailable",503);return}
  sort.Slice(shows,func(i,j int)bool{return shows[i].LastWatched.After(shows[j].LastWatched)})
  w.Header().Set("Content-Type","text/plain; charset=utf-8")
  fmt.Fprintln(w,"Episode continuity preview — Trakt only. No Stremio watch state changed.")
  count:=0;seen:=map[string]bool{}
  for _,s:=range shows {
   id:=s.Show.IDs.IMDb
   if !catalog.ValidIMDbID(id)||seen[id]{continue};seen[id]=true
   var p struct{Next *struct{Season int `json:"season"`; Number int `json:"number"`} `json:"next_episode"`}
   if c.request(ctx,"GET","https://api.trakt.tv/shows/"+id+"/progress/watched",access,nil,&p)!=nil{fmt.Fprintf(w,"%s — progress unavailable\n",id)}else if p.Next!=nil&&p.Next.Season>0&&p.Next.Number>0{fmt.Fprintf(w,"%s — next: season %d, episode %d\n",id,p.Next.Season,p.Next.Number)}else{fmt.Fprintf(w,"%s — no confirmed next regular episode\n",id)}
   count++;if count>=5{break}
  }
  if count==0{fmt.Fprintln(w,"No recent shows with verified IMDb IDs yet.")}
 }

 // Keep the password POST on the same origin. Some browsers block form
 // redirects to another origin under the deliberately restrictive CSP.
 // A normal hyperlink starts OAuth without forwarding the submitted password.
 func writeTraktConsentPage(w http.ResponseWriter,q url.Values) {
  w.Header().Set("Content-Type","text/html; charset=utf-8")
  target:=html.EscapeString("https://auth.trakt.tv/oauth/authorize?"+q.Encode())
  fmt.Fprintf(w,`<!doctype html><html lang="en"><meta charset="utf-8"><title>Authorize Trakt</title><h1>Ready to connect Trakt</h1><p>Your private setup key has been verified. Continue within 10 minutes to authorize viewing-history access.</p><p><a href="%s" rel="noreferrer">Continue to Trakt authorization</a></p><p>Do not share this link. If it expires, return to <a href="/trakt/setup">the setup page</a>.</p></html>`,target)
 }
