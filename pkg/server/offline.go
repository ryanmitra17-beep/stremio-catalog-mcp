package server

import (
 "context"
 "crypto/hmac"
 "crypto/sha256"
 "encoding/hex"
 "encoding/json"
 "errors"
 "fmt"
 "html/template"
 "io"
 "net/http"
 "net/url"
 "os"
 "path"
 "reflect"
 "regexp"
 "strconv"
 "strings"
 "time"

 "github.com/amxv/stremio-catalog-mcp/pkg/catalog"
 "github.com/amxv/stremio-catalog-mcp/pkg/stremio"
)

const offlineDestination = "https://stremio-curator-backend.vercel.app/offline/tick"
const offlineAPI = "https://api.torbox.app/v1/api/"
var offlineClient = &http.Client{Timeout: 12*time.Second, CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}}
var offlineErr = errors.New("offline provider unavailable")
type offlineFile struct { ID int64 `json:"id"`; Name string `json:"name"`; Short string `json:"short_name"`; Size int64 `json:"size"` }
type offlineItem struct { ID int64 `json:"id"`; Name string `json:"name"`; Kind string `json:"download_type"`; Finished bool `json:"download_finished"`; Present bool `json:"download_present"`; Files []offlineFile `json:"files"` }
type offlineChoice struct { Value, Name, Size string; Item offlineItem; File offlineFile }
func offlineFetch(ctx context.Context, endpoint string, q url.Values, key string, out any)error{
 req,e:=http.NewRequestWithContext(ctx,http.MethodGet,offlineAPI+endpoint+"?"+q.Encode(),nil);if e!=nil{return offlineErr}
 req.Header.Set("Authorization","Bearer "+key)
 res,e:=offlineClient.Do(req);if e!=nil{return offlineErr};defer res.Body.Close()
 if res.StatusCode!=200{return offlineErr}
 var envelope struct{Success bool `json:"success"`;Data json.RawMessage `json:"data"`}
 if json.NewDecoder(io.LimitReader(res.Body,4<<20)).Decode(&envelope)!=nil||!envelope.Success||json.Unmarshal(envelope.Data,out)!=nil{return offlineErr};return nil
}
func offlineKind(k string)(string,string){switch k{case "torrent":return "torrents","torrent_id";case "usenet":return "usenet","usenet_id";case "webdl":return "webdl","web_id"};return "",""}
func offlineSearch(ctx context.Context, key, query string, episode *regexp.Regexp)([]offlineChoice,error){
 if strings.TrimSpace(key)==""||len(query)==0||len(query)>200||len(strings.Fields(query))>10{return nil,offlineErr}
 q:=url.Values{"query":{query},"files":{"true"},"limit":{"20"}}
 var items []offlineItem
 if e:=offlineFetch(ctx,"downloads/search",q,key,&items);e!=nil{return nil,e}
 result:=[]offlineChoice{}; seen:=map[string]bool{}
 for _,item:=range items { p,_:=offlineKind(item.Kind);if p==""||!item.Finished||!item.Present||item.ID<=0{continue}
 for _,f:=range item.Files{if f.ID<0||f.Size<=0{continue};name:=f.Short;if name==""{name=path.Base(f.Name)}
 switch strings.ToLower(path.Ext(name)){case ".mkv",".mp4",".m4v",".mov",".avi",".webm",".ts":default:continue}
 if episode!=nil&&!episode.MatchString(name){continue}
 value:=fmt.Sprintf("%s:%d:%d",item.Kind,item.ID,f.ID);if seen[value]{continue};seen[value]=true
 result=append(result,offlineChoice{value,name,fmt.Sprintf("%.2f GB",float64(f.Size)/1e9),item,f});if len(result)>=30{return result,nil}
 }}
 return result,nil
}
func offlineVideo(kind,id string)(string,*regexp.Regexp,bool){
 parts:=strings.Split(id,":");if !catalog.ValidType(kind)||!catalog.ValidIMDbID(parts[0]){return "",nil,false}
 if kind=="movie"&&len(parts)==1{return parts[0],nil,true}
 if kind!="series"||len(parts)!=3{return "",nil,false}
 s,e:=strconv.Atoi(parts[1]);n,e2:=strconv.Atoi(parts[2]);if e!=nil||e2!=nil||s<0||s>999||n<=0||n>999{return "",nil,false}
 return parts[0],regexp.MustCompile(fmt.Sprintf("(?i)(?:^|[^a-z0-9])s0*%de0*%d(?:[^0-9]|$)",s,n)),true
}
func offlineTitle(ctx context.Context,kind,imdb string)(string,error){
 req,e:=http.NewRequestWithContext(ctx,http.MethodGet,"https://v3-cinemeta.strem.io/meta/"+kind+"/"+imdb+".json",nil);if e!=nil{return "",offlineErr}
 res,e:=offlineClient.Do(req);if e!=nil{return "",offlineErr};defer res.Body.Close()
 var body struct{ Meta struct{Name string `json:"name"`} `json:"meta"` }
 if res.StatusCode!=200||json.NewDecoder(io.LimitReader(res.Body,2<<20)).Decode(&body)!=nil{return "",offlineErr}
 name:=strings.TrimSpace(body.Meta.Name);if name==""||len(name)>200||len(strings.Fields(name))>10{return "",offlineErr};return name,nil
}
func offlineMAC(key,kind,id,exp string)string{
 h:=hmac.New(sha256.New,[]byte(key));fmt.Fprintf(h,"offline-page-v1\n%s\n%s\n%s",kind,id,exp);return hex.EncodeToString(h.Sum(nil))
}
func offlineValid(key,kind,id,exp,sig string,now time.Time)bool{
 n,e:=strconv.ParseInt(exp,10,64);if e!=nil||key==""||n<now.Unix()||n>now.Add(2*time.Hour).Unix(){return false}
 return hmac.Equal([]byte(sig),[]byte(offlineMAC(key,kind,id,exp)))
}
func offlineLink(ctx context.Context,key string,c offlineChoice)(string,error){
 fail:=func(code string)(string,error){fmt.Fprintln(os.Stderr,"offline link stage:",code);return "",offlineErr}
 endpoint,param:=offlineKind(c.Item.Kind);if endpoint==""{return fail("invalid_kind")}
 // Ask TorBox for its documented redirect and capture only the Location header.
 // Never follow it on Vercel and never return the API-key-bearing request URL.
 q:=url.Values{"token":{key},param:{strconv.FormatInt(c.Item.ID,10)},"file_id":{strconv.FormatInt(c.File.ID,10)},"append_name":{"true"},"redirect":{"true"}}
 req,e:=http.NewRequestWithContext(ctx,http.MethodGet,offlineAPI+endpoint+"/requestdl?"+q.Encode(),nil);if e!=nil{return fail("request")}
 res,e:=offlineClient.Do(req);if e!=nil{return fail("connection")};defer res.Body.Close()
 var link string
 if res.StatusCode>=300&&res.StatusCode<400 {link=res.Header.Get("Location")}else if res.StatusCode==200 {
  var envelope struct{Success bool `json:"success"`;Data json.RawMessage `json:"data"`}
  if json.NewDecoder(io.LimitReader(res.Body,1<<20)).Decode(&envelope)!=nil||!envelope.Success||json.Unmarshal(envelope.Data,&link)!=nil{return fail("invalid_response")}
 }else{return fail(fmt.Sprintf("http_%d",res.StatusCode))}
 u,e:=url.Parse(link);if e!=nil||u.Scheme!="https"||u.User!=nil||u.Hostname()==""||u.Port()!=""||strings.Contains(link,key)||strings.Contains(link,url.QueryEscape(key)){return fail("unsafe_link")}
 decoded,e:=url.QueryUnescape(link);if e!=nil||strings.Contains(decoded,key){return fail("credential_in_link")}
 // The authenticated TorBox API is the sole source of this URL. CDN regions
 // can use separate public domains. No arbitrary user URL is accepted or fetched.
 host:=strings.ToLower(u.Hostname())
 if host=="api.torbox.app"||!regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*\.[a-z]{2,}package server

import (
 "context"
 "crypto/hmac"
 "crypto/sha256"
 "encoding/hex"
 "encoding/json"
 "errors"
 "fmt"
 "html/template"
 "io"
 "net/http"
 "net/url"
 "os"
 "path"
 "reflect"
 "regexp"
 "strconv"
 "strings"
 "time"

 "github.com/amxv/stremio-catalog-mcp/pkg/catalog"
 "github.com/amxv/stremio-catalog-mcp/pkg/stremio"
)

const offlineDestination = "https://stremio-curator-backend.vercel.app/offline/tick"
const offlineAPI = "https://api.torbox.app/v1/api/"
var offlineClient = &http.Client{Timeout: 12*time.Second, CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}}
var offlineErr = errors.New("offline provider unavailable")
type offlineFile struct { ID int64 `json:"id"`; Name string `json:"name"`; Short string `json:"short_name"`; Size int64 `json:"size"` }
type offlineItem struct { ID int64 `json:"id"`; Name string `json:"name"`; Kind string `json:"download_type"`; Finished bool `json:"download_finished"`; Present bool `json:"download_present"`; Files []offlineFile `json:"files"` }
type offlineChoice struct { Value, Name, Size string; Item offlineItem; File offlineFile }
func offlineFetch(ctx context.Context, endpoint string, q url.Values, key string, out any)error{
 req,e:=http.NewRequestWithContext(ctx,http.MethodGet,offlineAPI+endpoint+"?"+q.Encode(),nil);if e!=nil{return offlineErr}
 req.Header.Set("Authorization","Bearer "+key)
 res,e:=offlineClient.Do(req);if e!=nil{return offlineErr};defer res.Body.Close()
 if res.StatusCode!=200{return offlineErr}
 var envelope struct{Success bool `json:"success"`;Data json.RawMessage `json:"data"`}
 if json.NewDecoder(io.LimitReader(res.Body,4<<20)).Decode(&envelope)!=nil||!envelope.Success||json.Unmarshal(envelope.Data,out)!=nil{return offlineErr};return nil
}
func offlineKind(k string)(string,string){switch k{case "torrent":return "torrents","torrent_id";case "usenet":return "usenet","usenet_id";case "webdl":return "webdl","web_id"};return "",""}
func offlineSearch(ctx context.Context, key, query string, episode *regexp.Regexp)([]offlineChoice,error){
 if strings.TrimSpace(key)==""||len(query)==0||len(query)>200||len(strings.Fields(query))>10{return nil,offlineErr}
 q:=url.Values{"query":{query},"files":{"true"},"limit":{"20"}}
 var items []offlineItem
 if e:=offlineFetch(ctx,"downloads/search",q,key,&items);e!=nil{return nil,e}
 result:=[]offlineChoice{}; seen:=map[string]bool{}
 for _,item:=range items { p,_:=offlineKind(item.Kind);if p==""||!item.Finished||!item.Present||item.ID<=0{continue}
 for _,f:=range item.Files{if f.ID<0||f.Size<=0{continue};name:=f.Short;if name==""{name=path.Base(f.Name)}
 switch strings.ToLower(path.Ext(name)){case ".mkv",".mp4",".m4v",".mov",".avi",".webm",".ts":default:continue}
 if episode!=nil&&!episode.MatchString(name){continue}
 value:=fmt.Sprintf("%s:%d:%d",item.Kind,item.ID,f.ID);if seen[value]{continue};seen[value]=true
 result=append(result,offlineChoice{value,name,fmt.Sprintf("%.2f GB",float64(f.Size)/1e9),item,f});if len(result)>=30{return result,nil}
 }}
 return result,nil
}
func offlineVideo(kind,id string)(string,*regexp.Regexp,bool){
 parts:=strings.Split(id,":");if !catalog.ValidType(kind)||!catalog.ValidIMDbID(parts[0]){return "",nil,false}
 if kind=="movie"&&len(parts)==1{return parts[0],nil,true}
 if kind!="series"||len(parts)!=3{return "",nil,false}
 s,e:=strconv.Atoi(parts[1]);n,e2:=strconv.Atoi(parts[2]);if e!=nil||e2!=nil||s<0||s>999||n<=0||n>999{return "",nil,false}
 return parts[0],regexp.MustCompile(fmt.Sprintf("(?i)(?:^|[^a-z0-9])s0*%de0*%d(?:[^0-9]|$)",s,n)),true
}
func offlineTitle(ctx context.Context,kind,imdb string)(string,error){
 req,e:=http.NewRequestWithContext(ctx,http.MethodGet,"https://v3-cinemeta.strem.io/meta/"+kind+"/"+imdb+".json",nil);if e!=nil{return "",offlineErr}
 res,e:=offlineClient.Do(req);if e!=nil{return "",offlineErr};defer res.Body.Close()
 var body struct{ Meta struct{Name string `json:"name"`} `json:"meta"` }
 if res.StatusCode!=200||json.NewDecoder(io.LimitReader(res.Body,2<<20)).Decode(&body)!=nil{return "",offlineErr}
 name:=strings.TrimSpace(body.Meta.Name);if name==""||len(name)>200||len(strings.Fields(name))>10{return "",offlineErr};return name,nil
}
func offlineMAC(key,kind,id,exp string)string{
 h:=hmac.New(sha256.New,[]byte(key));fmt.Fprintf(h,"offline-page-v1\n%s\n%s\n%s",kind,id,exp);return hex.EncodeToString(h.Sum(nil))
}
func offlineValid(key,kind,id,exp,sig string,now time.Time)bool{
 n,e:=strconv.ParseInt(exp,10,64);if e!=nil||key==""||n<now.Unix()||n>now.Add(2*time.Hour).Unix(){return false}
 return hmac.Equal([]byte(sig),[]byte(offlineMAC(key,kind,id,exp)))
}
).MatchString(host)||strings.HasSuffix(host,".local")||strings.HasSuffix(host,".internal")||strings.HasSuffix(host,".localhost"){return fail("unsafe_host")}
 return link,nil
}
var offlinePage=template.Must(template.New("offline").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Download for offline</title><style>body{background:#13161b;color:#f4f5f6;font:16px system-ui;margin:0}main{max-width:560px;margin:auto;padding:32px 22px}h1{font-size:27px;line-height:1.2}p,small{color:#b8bfc9;line-height:1.55}label.file{display:flex;gap:12px;align-items:center;border:1px solid #3a424e;border-radius:12px;padding:15px;margin:10px 0;overflow-wrap:anywhere}input{accent-color:#a7bfff}button,.button{display:block;background:#a7bfff;color:#111827;padding:15px;border:0;border-radius:12px;text-align:center;font:600 16px system-ui;width:100%;box-sizing:border-box;margin-top:20px;text-decoration:none}.notice{border:1px solid #3a424e;padding:16px;border-radius:12px}code{overflow-wrap:anywhere;font-size:12px}</style><main><h1>Download for offline</h1>{{if .Error}}<p class="notice">{{.Error}}</p>{{else if .Link}}<p>Ready for VLC: {{.Title}}</p><a class="button" href="{{.Link}}" rel="noreferrer">Download file</a><p>On iPad or iPhone, touch and hold the button and copy its link. Open VLC, go to Network → Downloads, paste the link and start the download. The file is saved locally in VLC. Use the link promptly.</p>{{else}}<p>{{.Title}}</p>{{if .Choices}}<form method="post" action="{{.Action}}"><p>Select one completed video from your existing TorBox library.</p>{{range .Choices}}<label class="file"><input type="radio" name="file" value="{{.Value}}" required><span>{{.Name}}<br><small>{{.Size}}</small></span></label>{{end}}<label><input type="checkbox" name="permission" value="yes" required> I have permission to download this file.</label><button type="submit">Prepare download link</button></form>{{else}}<p class="notice">No matching completed video is available in your existing TorBox library. Nothing has been added or downloaded.</p>{{end}}{{end}}</main></html>`))
type offlinePageData struct{Title,Link,Error,Action string;Choices []offlineChoice}
func offlineRender(w http.ResponseWriter,data offlinePageData){w.Header().Set("Content-Type","text/html; charset=utf-8");_ = offlinePage.Execute(w,data)}
func OfflineHandler(w http.ResponseWriter,r *http.Request){
 w.Header().Set("Cache-Control","no-store");w.Header().Set("X-Content-Type-Options","nosniff");w.Header().Set("Referrer-Policy","no-referrer");w.Header().Set("X-Robots-Tag","noindex, nofollow")
 q:=r.URL.Query();resource:=q.Get("resource");rt:=runtimeFromEnv()
 if resource=="offline-tick"{offlineTick(w,r,rt);return}
 if resource=="offline-stream"{w.Header().Set("Access-Control-Allow-Origin","*");w.Header().Set("Access-Control-Allow-Methods","GET, HEAD, OPTIONS");if r.Method=="OPTIONS"{w.WriteHeader(204);return}}
 if rt.Store==nil||!bridgeMode(){http.NotFound(w,r);return}
 kind,id:=q.Get("type"),q.Get("id");imdb,episode,valid:=offlineVideo(kind,id);if !valid{http.NotFound(w,r);return}
 key:=strings.TrimSpace(os.Getenv("TORBOX_OFFLINE_API_KEY"));if key==""{http.NotFound(w,r);return}
 if resource=="offline-stream"{
 if !stremio.EqualToken(rt.FeedToken,q.Get("token"))||(r.Method!="GET"&&r.Method!="HEAD"){http.NotFound(w,r);return}
 state,e:=rt.Manager.Read(r.Context());if e!=nil||!state.OfflineEnabled{http.NotFound(w,r);return}
 exp:=strconv.FormatInt(time.Now().Add(90*time.Minute).Unix(),10)
 params:=url.Values{"type":{kind},"id":{id},"exp":{exp},"sig":{offlineMAC(rt.FeedToken,kind,id,exp)}}
 w.Header().Set("Content-Type","application/json");_ = json.NewEncoder(w).Encode(map[string]any{"streams":[]map[string]string{{"name":"Download for Offline","description":"Existing TorBox files • VLC on iPad/iPhone","externalUrl":strings.TrimRight(rt.BaseURL,"/")+"/offline/open?"+params.Encode()}}});return
 }
 if resource!="offline-page"||!offlineValid(rt.FeedToken,kind,id,q.Get("exp"),q.Get("sig"),time.Now())||(r.Method!="GET"&&r.Method!="POST"){http.NotFound(w,r);return}
 state,e:=rt.Manager.Read(r.Context());if e!=nil||!state.OfflineEnabled{http.NotFound(w,r);return}
 w.Header().Set("Content-Security-Policy","default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
 title,e:=offlineTitle(r.Context(),kind,imdb);if e!=nil{offlineRender(w,offlinePageData{Error:"Title lookup unavailable. Please try again."});return}
 choices,e:=offlineSearch(r.Context(),key,title,episode);if e!=nil{offlineRender(w,offlinePageData{Error:"TorBox library unavailable. Please try again."});return}
 params:=url.Values{"type":{kind},"id":{id},"exp":{q.Get("exp")},"sig":{q.Get("sig")}}
 data:=offlinePageData{Title:title,Choices:choices,Action:"/offline/open?"+params.Encode()}
 if r.Method=="POST"{r.Body=http.MaxBytesReader(w,r.Body,2048);if r.ParseForm()!=nil||r.PostForm.Get("permission")!="yes"{data.Error="Please confirm permission for the selected file.";offlineRender(w,data);return}
 for _,c:=range choices{if c.Value==r.PostForm.Get("file"){link,e:=offlineLink(r.Context(),key,c);if e!=nil{data.Error="Unable to prepare a download link. Please try again."}else{data.Title=c.Name;data.Link=link};offlineRender(w,data);return}}
 data.Error="That file is not currently available.";offlineRender(w,data);return }
 offlineRender(w,data)
}
func offlineTick(w http.ResponseWriter,r *http.Request,rt Runtime){
 w.Header().Set("Content-Type","application/json");if r.Method!="POST"{w.WriteHeader(405);return}
 b,e:=io.ReadAll(http.MaxBytesReader(w,r.Body,2048));if e!=nil||!validCuratorSignature(r.Header.Get("Upstash-Signature"),b,time.Now(),offlineDestination,os.Getenv("QSTASH_CURRENT_SIGNING_KEY"),os.Getenv("QSTASH_NEXT_SIGNING_KEY")){w.WriteHeader(401);return}
 var input struct{Mode,Query string};if json.Unmarshal(b,&input)!=nil{w.WriteHeader(400);return}
 result:="unavailable";count:=0
 ctx,cancel:=context.WithTimeout(r.Context(),50*time.Second);defer cancel()
 key:=strings.TrimSpace(os.Getenv("TORBOX_OFFLINE_API_KEY"))
 if rt.Store!=nil&&bridgeMode()&&key!=""{
 marker:=rt.Store.Key+":offline-preview-v1"
 switch input.Mode{case "preview":choices,e:=offlineSearch(ctx,key,input.Query,nil);if e==nil{count=len(choices);if count>0{if _,e=offlineLink(ctx,key,choices[0]);e!=nil{result="link_test_failed"}else if _,e=rt.Store.Do(ctx,"SET",marker,"verified","EX",7200);e==nil{result="preview_ready"}}else{result="no_completed_files"}}else{result="provider_unavailable"}
 case "active":raw,e:=rt.Store.Do(ctx,"GET",marker);if e==nil&&string(raw)==`"verified"`{result=rt.offlineEnable(ctx)}else{result="preview_required"}}
 }
 report:=map[string]any{"mode":input.Mode,"result":result,"eligible_file_count":count}
 body,_:=json.Marshal(report);fmt.Fprintln(os.Stderr,"offline report:",string(body));if result!="preview_ready"&&result!="enabled"{w.WriteHeader(503)};_,_=w.Write(body)
}
func (rt Runtime) offlineEnable(ctx context.Context)string{
 lock,e:=catalog.NewID();if e!=nil{return "lock_unavailable"};ok,e:=rt.Store.AcquireSyncLock(ctx,lock);if e!=nil||!ok{return "account_busy"};defer func(){c,cancel:=context.WithTimeout(context.Background(),3*time.Second);defer cancel();_=rt.Store.ReleaseSyncLock(c,lock)}()
 ss:=&catalog.RedisStore{URL:rt.Store.URL,Token:rt.Store.Token,Key:rt.Store.Key+":sports-v1"};sr,e:=ss.Load(ctx);var sports sportsState
 if e!=nil||json.Unmarshal([]byte(sr),&sports)!=nil||sports.Pending||!sports.ReinstallReconciled{return "layout_reconciliation_required"}
 current,e:=rt.Account.Get(ctx);if e!=nil||len(current)!=22{return "account_unavailable"}
 inverse,e:=sportsMove(current,!sports.Promoted);if e!=nil{return "layout_changed"}
 base,promoted:=orderHash(current),orderHash(inverse);if sports.Promoted{base,promoted=promoted,base};if base!=sports.BaseOrder||promoted!=sports.PromotedOrder{return "layout_changed"}
 pos:=0;if sports.Promoted{pos=1};feed,e:=stremio.ManifestURL(rt.BaseURL,rt.FeedToken);if e!=nil||sportsID(current[pos])!=stremio.AddonID||current[pos].TransportURL!=feed{return "feed_mismatch"}
 raw,e:=rt.Store.Load(ctx);var state catalog.State;if e!=nil||json.Unmarshal([]byte(raw),&state)!=nil||state.Validate()!=nil{return "catalog_unavailable"}
 expected:=stremio.BuildManifest(state);var actual stremio.Manifest
 if json.Unmarshal(current[pos].Manifest,&actual)!=nil||actual.Name!="Personal Recommendations"||!reflect.DeepEqual(expected.Catalogs,actual.Catalogs){return "catalog_mismatch"}
 latest,e:=rt.Account.Get(ctx);if e!=nil||!reflect.DeepEqual(latest,current){return "account_changed"}
 if !state.OfflineEnabled{if rt.Account.BeforeReplace==nil||rt.Account.BeforeReplace(ctx,latest)!=nil{return "backup_failed"};state.OfflineEnabled=true;state.Revision++;next,_:=json.Marshal(state);ok,e:=rt.Store.CAS(ctx,raw,string(next));if e!=nil||!ok{return "catalog_conflict"}}
 expected=stremio.BuildManifest(state)
 // A refresh can update the installed manifest automatically, preserving the complete account.
 verified,e:=rt.Account.Get(ctx);if e!=nil||orderHash(verified)!=orderHash(current){return "manifest_refresh_uncertain"}
 if json.Unmarshal(verified[pos].Manifest,&actual)==nil&&reflect.DeepEqual(actual.Resources,expected.Resources)&&reflect.DeepEqual(actual.Catalogs,expected.Catalogs){return "enabled"}
 // Do not overwrite the account if the refresh has not yet propagated.
 return "manifest_refresh_pending"
}
