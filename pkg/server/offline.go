package server

import (
 "context"
 "crypto/hmac"
 "crypto/sha256"
 "encoding/hex"
 "encoding/json"
 "encoding/xml"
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
const offlineDAVOrigin = "https://webdav.torbox.app"
type offlineDAVEntry struct { URL *url.URL; Name string; Directory bool; Size int64 }
type offlineDAVResponse struct {
 Href string `xml:"href"`
 Propstats []struct {
  Status string `xml:"status"`
  Prop struct {
   DisplayName string `xml:"displayname"`
   Length string `xml:"getcontentlength"`
   Resource struct { Collection *struct{} `xml:"collection"` } `xml:"resourcetype"`
  } `xml:"prop"`
 } `xml:"propstat"`
}
func offlineDAVURL(base *url.URL, href,key string)(*url.URL,bool){
 if href==""||strings.Contains(href,key)||strings.Contains(href,url.QueryEscape(key)){return nil,false}
 h,e:=url.Parse(href);if e!=nil{return nil,false};u:=base.ResolveReference(h)
 if u.Scheme!="https"||u.Host!="webdav.torbox.app"||u.User!=nil||u.RawQuery!=""||u.Fragment!=""||strings.Contains(u.Path,key)||strings.Contains(u.String(),key){return nil,false}
 if strings.ContainsAny(u.Path,"\r\n\x00")||strings.Contains(u.Path,"\\"){return nil,false}
 return u,true
}
func offlineDAVList(ctx context.Context,key string,dir *url.URL,depth string)([]offlineDAVEntry,error){
 if _,ok:=offlineDAVURL(dir,dir.String(),key);!ok{return nil,offlineErr}
 req,e:=http.NewRequestWithContext(ctx,"PROPFIND",dir.String(),strings.NewReader(`<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:displayname/><d:resourcetype/><d:getcontentlength/></d:prop></d:propfind>`));if e!=nil{return nil,offlineErr}
 req.SetBasicAuth("torbox",key);req.Header.Set("Depth",depth);req.Header.Set("Content-Type","application/xml; charset=utf-8")
 res,e:=offlineClient.Do(req);if e!=nil{fmt.Fprintln(os.Stderr,"offline dav: connection");return nil,offlineErr};defer res.Body.Close()
 if res.StatusCode!=207{fmt.Fprintf(os.Stderr,"offline dav: http_%d\n",res.StatusCode);return nil,offlineErr}
 var body struct{ Responses []offlineDAVResponse `xml:"response"` }
 if xml.NewDecoder(io.LimitReader(res.Body,6<<20)).Decode(&body)!=nil{fmt.Fprintln(os.Stderr,"offline dav: invalid_xml");return nil,offlineErr}
 entries:=[]offlineDAVEntry{}
 for _,r:=range body.Responses {u,ok:=offlineDAVURL(dir,r.Href,key);if !ok{continue}
 for _,p:=range r.Propstats{if !strings.Contains(p.Status," 200 "){continue}
  size,_:=strconv.ParseInt(strings.TrimSpace(p.Prop.Length),10,64)
  name:=p.Prop.DisplayName;if name==""{name=path.Base(strings.TrimSuffix(u.Path,"/"))}
  entries=append(entries,offlineDAVEntry{u,name,p.Prop.Resource.Collection!=nil,size});break
 }}
 return entries,nil
}
func offlineDAVName(s string)string{return strings.ToLower(strings.TrimSpace(path.Base(strings.ReplaceAll(s,"\\","/"))))}
func offlineDAVCandidate(c offlineChoice,e offlineDAVEntry)bool {
 if e.Directory||e.Size!=c.File.Size{return false}
 name:=offlineDAVName(e.Name);alternate:=offlineDAVName(e.URL.Path)
 return name==offlineDAVName(c.Name)||name==offlineDAVName(c.File.Name)||alternate==offlineDAVName(c.Name)||alternate==offlineDAVName(c.File.Name)
}
func offlineDAVFolder(c offlineChoice,e offlineDAVEntry)bool{
 if !e.Directory{return false};n:=offlineDAVName(e.Name);p:=offlineDAVName(e.URL.Path)
 if n==offlineDAVName(c.Item.Name)||p==offlineDAVName(c.Item.Name){return true}
 parent:=offlineDAVName(path.Dir(c.File.Name))
 if parent!="."&&parent!=""&&(n==parent||p==parent){return true}
 switch n{case "torrents","torrent","usenet","web downloads","webdl","downloads","all","all downloads","files":return true}
 return false
}
func offlineLink(ctx context.Context,key string,c offlineChoice)(string,error){
 root,_:=url.Parse(offlineDAVOrigin+"/")
 queue:=[]*url.URL{root};seen:=map[string]bool{};matches:=map[string]*url.URL{}
 // Read only shallow directory metadata, and traverse known library folders
 // or the exact existing matched item's folder. Never read media bytes.
 for len(queue)>0&&len(seen)<8{
  u:=queue[0];queue=queue[1:];if seen[u.String()]{continue};seen[u.String()]=true
  entries,e:=offlineDAVList(ctx,key,u,"1");if e!=nil{return "",e}
  for _,entry:=range entries{
   if offlineDAVCandidate(c,entry){matches[entry.URL.String()]=entry.URL}
   if offlineDAVFolder(c,entry)&&strings.TrimSuffix(entry.URL.Path,"/")!=strings.TrimSuffix(u.Path,"/"){
    v:=*entry.URL;if !strings.HasSuffix(v.Path,"/"){v.Path+="/";v.RawPath=""};if !seen[v.String()]{queue=append(queue,&v)}
   }
  }
  if len(matches)>0{break}
 }
 if len(matches)!=1{fmt.Fprintln(os.Stderr,"offline dav: matching_file_unavailable_or_ambiguous");return "",offlineErr}
 for _,u:=range matches{
  entries,e:=offlineDAVList(ctx,key,u,"0");if e!=nil{return "",e}
  for _,entry:=range entries{if entry.URL.String()==u.String()&&offlineDAVCandidate(c,entry){return u.String(),nil}}
 }
 fmt.Fprintln(os.Stderr,"offline dav: file_metadata_mismatch");return "",offlineErr
}
var offlinePage=template.Must(template.New("offline").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Download for offline</title><style>body{background:#13161b;color:#f4f5f6;font:16px system-ui;margin:0}main{max-width:560px;margin:auto;padding:32px 22px}h1{font-size:27px;line-height:1.2}p,small{color:#b8bfc9;line-height:1.55}label.file{display:flex;gap:12px;align-items:center;border:1px solid #3a424e;border-radius:12px;padding:15px;margin:10px 0;overflow-wrap:anywhere}input{accent-color:#a7bfff}button,.button{display:block;background:#a7bfff;color:#111827;padding:15px;border:0;border-radius:12px;text-align:center;font:600 16px system-ui;width:100%;box-sizing:border-box;margin-top:20px;text-decoration:none}.notice{border:1px solid #3a424e;padding:16px;border-radius:12px}code{overflow-wrap:anywhere;font-size:12px}</style><main><h1>Download for offline</h1>{{if .Error}}<p class="notice">{{.Error}}</p>{{else if .Link}}<p>Ready to save: {{.Title}}</p><a class="button" href="{{.Link}}" rel="noreferrer">Open secure WebDAV file</a><p>Safari may ask for your TorBox email and password. Enter them only on webdav.torbox.app. Touch and hold the link and choose Download Linked File if available. After downloading, open Files → Downloads and move the video to On My iPad (or On My iPhone) → VLC. You can then play it offline in VLC. No account credential is included in the link.</p>{{else}}<p>{{.Title}}</p>{{if .Choices}}<form method="post" action="{{.Action}}"><p>Select one completed video from your existing TorBox library.</p>{{range .Choices}}<label class="file"><input type="radio" name="file" value="{{.Value}}" required><span>{{.Name}}<br><small>{{.Size}}</small></span></label>{{end}}<label><input type="checkbox" name="permission" value="yes" required> I have permission to download this file.</label><button type="submit">Prepare secure file link</button></form>{{else}}<p class="notice">No matching completed video is available in your existing TorBox library. Nothing has been added or downloaded.</p>{{end}}{{end}}</main></html>`))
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
 w.Header().Set("Content-Type","application/json");_ = json.NewEncoder(w).Encode(map[string]any{"streams":[]map[string]string{{"name":"Download for Offline","description":"Existing TorBox files • Save to VLC on iPad/iPhone","externalUrl":strings.TrimRight(rt.BaseURL,"/")+"/offline/open?"+params.Encode()}}});return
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
 marker:=rt.Store.Key+":offline-webdav-preview-v1"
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
 // The signed, tested activation was explicitly approved. Preserve the
 // descriptor's existing unknown fields and change ONLY resources and version.
 if json.Unmarshal(verified[pos].Manifest,&actual)!=nil||actual.ID!=expected.ID||actual.Name!=expected.Name||!reflect.DeepEqual(actual.Catalogs,expected.Catalogs)||!reflect.DeepEqual(actual.Types,expected.Types)||!reflect.DeepEqual(actual.Resources,[]string{"catalog"}){return "manifest_mismatch"}
 latest,e=rt.Account.Get(ctx);if e!=nil||!reflect.DeepEqual(latest,verified){return "account_changed"}
 if rt.Account.BeforeReplace==nil||rt.Account.BeforeReplace(ctx,latest)!=nil{return "backup_failed"}
 var manifest map[string]json.RawMessage
 if json.Unmarshal(latest[pos].Manifest,&manifest)!=nil{return "manifest_mismatch"}
 manifest["resources"],_=json.Marshal(expected.Resources);manifest["version"],_=json.Marshal(expected.Version)
 modified,e:=json.Marshal(manifest);if e!=nil{return "manifest_mismatch"}
 desired:=append([]stremio.Descriptor(nil),latest...);desired[pos].Manifest=modified
 if orderHash(desired)!=orderHash(latest){return "layout_changed"}
 guard:=&catalog.RedisStore{URL:rt.Store.URL,Token:rt.Store.Token,Key:rt.Store.Key+":offline-manifest-install-v1"}
 ok,e=guard.CAS(ctx,"","started");if e!=nil||!ok{return "manifest_install_reconciliation_required"}
 _=rt.Account.Set(ctx,desired)
 final,e:=rt.Account.Get(ctx);if e!=nil||orderHash(final)!=orderHash(latest){return "manifest_install_uncertain"}
 var installed stremio.Manifest
 if json.Unmarshal(final[pos].Manifest,&installed)!=nil||installed.ID!=expected.ID||installed.Name!=expected.Name||!reflect.DeepEqual(installed.Catalogs,expected.Catalogs)||!reflect.DeepEqual(installed.Resources,expected.Resources)||!reflect.DeepEqual(installed.Types,expected.Types){return "manifest_install_uncertain"}
 for i:=range final{if i==pos{continue};var a,b struct{Catalogs json.RawMessage `json:"catalogs"`};if json.Unmarshal(final[i].Manifest,&a)!=nil||json.Unmarshal(latest[i].Manifest,&b)!=nil{return "layout_verification_uncertain"};var x,y any;if json.Unmarshal(a.Catalogs,&x)!=nil&&len(a.Catalogs)>0{return "layout_verification_uncertain"};if json.Unmarshal(b.Catalogs,&y)!=nil&&len(b.Catalogs)>0{return "layout_verification_uncertain"};if !reflect.DeepEqual(x,y){return "layout_verification_uncertain"}}
 _,_=guard.CAS(ctx,"started","verified");return "enabled"
}
