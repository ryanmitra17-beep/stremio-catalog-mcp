package server

// The scheduler accepts no arbitrary layout edits. A signed tick observes
// fixed teams, and moves only the existing Sports Streams addon. Default is
// disabled: deployment alone cannot change the user's Stremio board.
import (
 "context"
 "crypto/hmac"
 "crypto/sha256"
 "encoding/base64"
 "encoding/hex"
 "encoding/json"
 "errors"
 "fmt"
 "io"
 "net/http"
 "net/url"
 "os"
 "reflect"
 "strings"
 "time"

 "github.com/amxv/stremio-catalog-mcp/pkg/catalog"
 "github.com/amxv/stremio-catalog-mcp/pkg/stremio"
)

const sportsAddon = "community.sports.fly"
const sportsXperience = "app.xperience.e8fc9807-42aa-4c9a-a9c6-4b938eda0946"
const sportsTrakt = "org.trakt.215c65f7"
const sportsDestination = "https://stremio-curator-backend.vercel.app/sports/tick"

type sportsMatch struct { ID string `json:"id"`; Start time.Time `json:"start"`; State string `json:"state"`; Team string `json:"team"` }
type sportsState struct {
 LastTick time.Time `json:"last_tick"`; CricketAt time.Time `json:"cricket_at"`; CricketSource string `json:"cricket_source"`; CricketOK bool `json:"cricket_ok"`; Cricket []sportsMatch `json:"cricket"`
 LastActive time.Time `json:"last_active"`; LastFootballActive time.Time `json:"last_football_active"`; LastCricketActive time.Time `json:"last_cricket_active"`; InactiveSince time.Time `json:"inactive_since"`; Promoted bool `json:"promoted"`; Pending bool `json:"pending"`; ReinstallReconciled bool `json:"reinstall_reconciled,omitempty"`; BaseOrder string `json:"base_order"`; PromotedOrder string `json:"promoted_order"`
}
type sportsReport struct { Mode string `json:"mode"`; Decision string `json:"decision"`; FootballOK bool `json:"football_ok"`; CricketOK bool `json:"cricket_ok"`; Active []string `json:"active_teams,omitempty"`; Changed bool `json:"changed"`; Promoted bool `json:"promoted"` }

// QStash documents HS256, Upstash issuer, exact destination URL, times, and
// base64url SHA256 body. Neither the JWT nor signing keys are returned/logged.
func validSportsSignature(jwt string, body []byte, now time.Time, keys ...string) bool { return validCuratorSignature(jwt,body,now,sportsDestination,keys...) }
func validCuratorSignature(jwt string, body []byte, now time.Time, destination string, keys ...string) bool {
 if len(jwt)>8192 { fmt.Fprintln(os.Stderr,"sports signature: oversized"); return false }; parts:= strings.Split(jwt,"."); if len(parts)!=3 { fmt.Fprintln(os.Stderr,"sports signature: missing or malformed"); return false }
 dec:=base64.RawURLEncoding; h,e:=dec.DecodeString(parts[0]); if e!=nil{fmt.Fprintln(os.Stderr,"sports signature: header encoding");return false}; var header struct{Alg string `json:"alg"`}; if json.Unmarshal(h,&header)!=nil || header.Alg!="HS256" {fmt.Fprintln(os.Stderr,"sports signature: algorithm");return false}
 sig,e:=dec.DecodeString(parts[2]); if e!=nil || len(sig)!=sha256.Size{fmt.Fprintln(os.Stderr,"sports signature: signature encoding");return false}; valid:=false
 for _,key:=range keys { if len(key)<16 {continue}; mac:=hmac.New(sha256.New,[]byte(key)); mac.Write([]byte(parts[0]+"."+parts[1])); if hmac.Equal(sig,mac.Sum(nil)){valid=true} }; if !valid{fmt.Fprintln(os.Stderr,"sports signature: MAC mismatch or missing keys");return false}
 raw,e:=dec.DecodeString(parts[1]); if e!=nil{fmt.Fprintln(os.Stderr,"sports signature: payload encoding");return false}; var claims struct { Iss string `json:"iss"`; Sub string `json:"sub"`; Exp int64 `json:"exp"`; Nbf int64 `json:"nbf"`; Iat int64 `json:"iat"`; Body string `json:"body"` }; if json.Unmarshal(raw,&claims)!=nil{fmt.Fprintln(os.Stderr,"sports signature: payload parsing");return false}
 if claims.Iss!="Upstash" {fmt.Fprintln(os.Stderr,"sports signature: issuer mismatch");return false}; if claims.Sub!=destination {fmt.Fprintln(os.Stderr,"sports signature: destination mismatch");return false}; if claims.Exp<=now.Unix() {fmt.Fprintln(os.Stderr,"sports signature: expired");return false}; if claims.Nbf>now.Unix()+60 {fmt.Fprintln(os.Stderr,"sports signature: not yet valid");return false}; if claims.Iat>now.Unix()+60 {fmt.Fprintln(os.Stderr,"sports signature: issued in future");return false}
 sum:=sha256.Sum256(body); want:=dec.EncodeToString(sum[:]); ok:=hmac.Equal([]byte(strings.TrimRight(claims.Body,"=")),[]byte(want)); if !ok {fmt.Fprintln(os.Stderr,"sports signature: body mismatch")}; return ok
}

func SportsHandler(w http.ResponseWriter,r *http.Request) {
 w.Header().Set("Cache-Control","no-store"); w.Header().Set("Content-Type","application/json"); w.Header().Set("X-Content-Type-Options","nosniff")
 if r.Method!=http.MethodPost {w.WriteHeader(405); return}
 b,err:=io.ReadAll(http.MaxBytesReader(w,r.Body,2048)); if err!=nil {w.WriteHeader(400);return}
 if !validSportsSignature(r.Header.Get("Upstash-Signature"),b,time.Now(),os.Getenv("QSTASH_CURRENT_SIGNING_KEY"),os.Getenv("QSTASH_NEXT_SIGNING_KEY")){w.WriteHeader(401);return}
 ctx,cancel:=context.WithTimeout(r.Context(),45*time.Second); defer cancel()
 report,err:=runtimeFromEnv().sportsTick(ctx,time.Now().UTC()); if err!=nil {w.WriteHeader(503); _=json.NewEncoder(w).Encode(map[string]string{"status":"paused_or_unavailable"});return}; fmt.Fprintf(os.Stderr,"sports report: mode=%s decision=%s football_ok=%t cricket_ok=%t changed=%t promoted=%t\n",report.Mode,report.Decision,report.FootballOK,report.CricketOK,report.Changed,report.Promoted); _=json.NewEncoder(w).Encode(report)
}

var sportsHTTP=&http.Client{Timeout:7*time.Second,CheckRedirect:func(_ *http.Request,_ []*http.Request) error{return errors.New("redirect forbidden")}}
func sportsJSON(ctx context.Context,endpoint,header,key string,out any) error {
 req,err:=http.NewRequestWithContext(ctx,http.MethodGet,endpoint,nil); if err!=nil{return errors.New("invalid provider request")}; if header!=""{req.Header.Set(header,key)}
 resp,err:=sportsHTTP.Do(req); if err!=nil{return errors.New("provider unavailable")}; defer resp.Body.Close(); if resp.StatusCode!=200{return errors.New("provider status unavailable")}; if json.NewDecoder(io.LimitReader(resp.Body,2<<20)).Decode(out)!=nil{return errors.New("invalid provider response")}; return nil
}
func footballMatches(ctx context.Context,now time.Time)([]sportsMatch,bool){
 key:=os.Getenv("FOOTBALL_DATA_API_KEY"); if key==""{key=os.Getenv("FOOTBALLDATA_API_KEY")}; if key==""{return nil,false}; out:=[]sportsMatch{}; allOK:=true
 for _,team:=range []struct{ID int;Name string}{{66,"Manchester United"},{86,"Real Madrid"},{770,"England men’s football"},{760,"Spain men’s football"},{773,"France men’s football"},{764,"Brazil men’s football"}} {
  var data struct { Matches *[]struct{ ID int `json:"id"`; UTCDate time.Time `json:"utcDate"`; Status string `json:"status"`; Home struct{ID int `json:"id"`} `json:"homeTeam"`; Away struct{ID int `json:"id"`} `json:"awayTeam"` } `json:"matches"` }
  endpoint:=fmt.Sprintf("https://api.football-data.org/v4/teams/%d/matches?dateFrom=%s&dateTo=%s&limit=100",team.ID,now.Add(-24*time.Hour).Format("2006-01-02"),now.Add(48*time.Hour).Format("2006-01-02"))
  teamCtx,cancelTeam:=context.WithTimeout(ctx,4*time.Second); fetchErr:=sportsJSON(teamCtx,endpoint,"X-Auth-Token",key,&data); cancelTeam(); if fetchErr!=nil || data.Matches==nil {allOK=false;continue}
  for _,m:=range *data.Matches{ if m.ID<=0 || m.UTCDate.IsZero() || (m.Home.ID!=team.ID && m.Away.ID!=team.ID){allOK=false;continue}; state:=""; switch m.Status {case "TIMED":state="scheduled";if now.After(m.UTCDate.Add(20*time.Minute)){allOK=false};case "IN_PLAY","PAUSED":state="live";case "FINISHED","AWARDED","CANCELLED","POSTPONED","SUSPENDED":state="ended";case "SCHEDULED":continue;default:allOK=false;continue}; out=append(out,sportsMatch{fmt.Sprintf("football:%d",m.ID),m.UTCDate,state,team.Name}) }
 }; return out,allOK
}
func cricketTeam(s string)string {switch strings.ToLower(strings.TrimSpace(s)){case "india":return "India men's cricket";case "australia":return "Australia men's cricket";case "new zealand":return "New Zealand men's cricket";case "royal challengers bengaluru","royal challengers bangalore":return "Royal Challengers Bengaluru";case "kolkata knight riders":return "Kolkata Knight Riders"};return ""}
// eCricScore provides past/upcoming/live matches together in a single, non-paginated response.
func cricketFeedTeam(s string)string {s=strings.TrimSpace(s); if i:=strings.LastIndex(s," ["); i>=0&&strings.HasSuffix(s,"]"){s=s[:i]}; return cricketTeam(s)}
func cricketMatches(ctx context.Context,now time.Time)([]sportsMatch,bool){
 key:=os.Getenv("CRICKET_DATA_API_KEY"); if key==""{return nil,false}
 var data struct {Status string `json:"status"`; Info struct{TotalRows *int `json:"totalRows"`} `json:"info"`; Data *[]struct{ID string `json:"id"`; Team1 string `json:"t1"`; Team2 string `json:"t2"`; Series string `json:"series"`; Date string `json:"dateTimeGMT"`; MatchState string `json:"ms"`} `json:"data"` }
 if sportsJSON(ctx,"https://api.cricapi.com/v1/cricScore?apikey="+url.QueryEscape(key),"","",&data)!=nil || data.Status!="success" || data.Data==nil{return nil,false}
 out:=[]sportsMatch{}; ok:=data.Info.TotalRows==nil||*data.Info.TotalRows<=len(*data.Data)
 for _,m:=range *data.Data {
  n:=strings.ToLower(m.Series); if strings.Contains(n,"women")||strings.Contains(n,"under-19")||strings.Contains(n,"u19")||strings.Contains(n,"under 19"){continue}
  for _,name:=range []string{m.Team1,m.Team2}{team:=cricketFeedTeam(name);if team==""{continue}
   start,e:=time.Parse(time.RFC3339,m.Date);if e!=nil{start,e=time.Parse("2006-01-02T15:04:05",m.Date)};if e!=nil||m.ID==""{ok=false;continue}
   state:="";switch strings.ToLower(m.MatchState){case "fixture":state="scheduled";if now.After(start.Add(20*time.Minute)){ok=false};case "live":state="live";case "result":state="ended";default:ok=false;continue}
   out=append(out,sportsMatch{"cricket:"+m.ID,start,state,team})
  }
 }
 return out,ok
}

func recentUnknownSports(now,last time.Time,ok bool)bool{return !ok&&!last.IsZero()&&now.Sub(last)<60*time.Minute}
func activeSports(now time.Time,matches []sportsMatch)[]string {seen:=map[string]bool{}; out:=[]string{}; for _,m:=range matches {if m.State=="live" || (m.State=="scheduled" && !now.Before(m.Start.Add(-30*time.Minute)) && now.Before(m.Start.Add(20*time.Minute))) {if !seen[m.Team]{out=append(out,m.Team);seen[m.Team]=true}}};return out}
func sportsID(d stremio.Descriptor)string {var v struct{ID string `json:"id"`}; _=json.Unmarshal(d.Manifest,&v); return v.ID}
// Hash the ordered IDs+transport URLs; never store or return URLs. Manifest
// refreshes do not invalidate this order guard, but any external move does.
func orderHash(addons []stremio.Descriptor)string {h:=sha256.New(); for _,d:=range addons{_ = json.NewEncoder(h).Encode([]string{sportsID(d),d.TransportURL})}; return hex.EncodeToString(h.Sum(nil))}
func sportsMove(addons []stremio.Descriptor,promote bool)([]stremio.Descriptor,error){
 if len(addons)<3{return nil,errors.New("unexpected addon layout")}; pos:=-1; for i,d:=range addons{if sportsID(d)==sportsAddon{if pos!=-1{return nil,errors.New("duplicate sports addon")};pos=i}}; if pos<0{return nil,errors.New("sports addon not installed")}
 start:=0;if !promote{start=1}
 personalPos:=-1
 for i,d:=range addons{if sportsID(d)==stremio.AddonID{if personalPos!=-1{return nil,errors.New("duplicate private recommender")};personalPos=i}}
 if personalPos!=-1{if personalPos!=start{return nil,errors.New("private recommender order changed")};start++}
 if start+1>=len(addons)||sportsID(addons[start])!=sportsXperience||sportsID(addons[start+1])!=sportsTrakt{return nil,errors.New("manual layout changed")}
 if promote&&pos!=len(addons)-1||!promote&&pos!=0{return nil,errors.New("sports position changed")}
 out:=make([]stremio.Descriptor,0,len(addons)); if promote{out=append(out,addons[pos]);out=append(out,addons[:pos]...)}else{out=append(out,addons[1:]...);out=append(out,addons[0])}; return out,nil
}
func (rt Runtime) sportsTick(ctx context.Context,now time.Time)(sportsReport,error){
 report:=sportsReport{Mode:"disabled",Decision:"no_write"}; mode:=os.Getenv("CURATOR_SPORTS_MODE"); if mode!="observe" && mode!="active"{return report,nil}; report.Mode=mode
 if rt.Store==nil||!bridgeMode(){return report,errors.New("missing private bridge")}; if mode=="active" {if err:=rt.hideSportsTodayOnce(ctx);err!=nil{fmt.Fprintln(os.Stderr,"sports Today hide needs reconciliation");return report,err}}; lock,err:=catalog.NewID();if err!=nil{return report,err}; locked,err:=rt.Store.AcquireSyncLock(ctx,lock); if err!=nil||!locked{return report,errors.New("busy")}; defer func(){c,cancel:=context.WithTimeout(context.Background(),3*time.Second);defer cancel();_=rt.Store.ReleaseSyncLock(c,lock)}()
 store:=&catalog.RedisStore{URL:rt.Store.URL,Token:rt.Store.Token,Key:rt.Store.Key+":sports-v1"}; raw,err:=store.Load(ctx);if err!=nil{return report,err}; state:=sportsState{};if raw!=""&&json.Unmarshal([]byte(raw),&state)!=nil{return report,errors.New("invalid sports state")}; report.Promoted=state.Promoted
 save:=func()error{b,e:=json.Marshal(state);if e!=nil{return e}; ok,e:=store.CAS(ctx,raw,string(b));if e!=nil||!ok{return errors.New("sports state conflict")};raw=string(b);return nil}
 if state.Pending{report.Decision="manual_reconciliation_required";return report,nil}
 if mode=="active" {if err:=rt.staticXperienceOnlyOnce(ctx);err!=nil{fmt.Fprintln(os.Stderr,"static Xperience-only cleanup requires reconciliation");return report,err}}
 // The user reinstalled Sports Streams and authorized restoration. Reconcile once
 // only, and only on the observed 21-addon baseline with Xperience/Trakt first
 // and the unique Sports Streams addon last. Never overwrite other addon order.
 if mode=="active" && !state.ReinstallReconciled {
  original,e:=rt.Account.Get(ctx);if e!=nil{return report,errors.New("reinstall account read unavailable")}
  if state.Promoted && orderHash(original)!=state.PromotedOrder {
   if len(original)!=21 {report.Decision="manual_layout_changed";return report,nil}
   if _,e=sportsMove(original,true);e!=nil{report.Decision="manual_layout_changed";return report,nil}
   state.Promoted=false;state.BaseOrder="";state.PromotedOrder="";state.LastTick=time.Time{};state.InactiveSince=time.Time{};report.Promoted=false
   fmt.Fprintln(os.Stderr,"sports reinstall baseline reconciled")
  }
  state.ReinstallReconciled=true;if err=save();err!=nil{return report,err}
 }
 if !state.LastTick.IsZero()&&now.Sub(state.LastTick)<4*time.Minute{report.Decision="duplicate_tick";return report,nil}; state.LastTick=now
 // Persist cricket throttle before calling provider. At most 72 calls/day, even on failures.
 refreshCricket:=state.CricketSource!="cricScore-v2"||state.CricketAt.IsZero()||now.Sub(state.CricketAt)>=20*time.Minute; if refreshCricket {state.CricketSource="cricScore-v2";state.CricketAt=now;state.CricketOK=false;state.Cricket=nil}; if err=save();err!=nil{return report,err}
 if refreshCricket{state.Cricket,state.CricketOK=cricketMatches(ctx,now)}; football,footballOK:=footballMatches(ctx,now); report.FootballOK=footballOK;report.CricketOK=state.CricketOK && now.Sub(state.CricketAt)<25*time.Minute
 footballActive:=activeSports(now,football); var cricketActive []string; if now.Sub(state.CricketAt)<25*time.Minute{cricketActive=activeSports(now,state.Cricket)}
 report.Active=append(footballActive,cricketActive...); active:=len(report.Active)>0
 // Track only providers which actually triggered a promotion. An unrelated incomplete feed must not block restoration.
 if !state.Promoted {state.LastFootballActive=time.Time{};state.LastCricketActive=time.Time{}}
 if len(footballActive)>0 {state.LastFootballActive=now}
 if len(cricketActive)>0 {state.LastCricketActive=now}
 if active{state.LastActive=now;state.InactiveSince=time.Time{}}
 // If a relevant feed goes missing, preserve the promotion for a limited grace period, then restore instead of getting stuck forever.
 uncertain:=state.Promoted&&(recentUnknownSports(now,state.LastFootballActive,report.FootballOK)||recentUnknownSports(now,state.LastCricketActive,report.CricketOK))
 if !active {if uncertain {state.InactiveSince=time.Time{}}else if state.InactiveSince.IsZero(){state.InactiveSince=now}}
 if err=save();err!=nil{return report,err}
 if !active&&uncertain{report.Decision="relevant_feed_grace";return report,nil}
 if !active&&!state.Promoted&&(!report.FootballOK||!report.CricketOK){report.Decision="data_incomplete_preserve_layout";return report,nil}
 if !active&&state.Promoted&&now.Sub(state.InactiveSince)<15*time.Minute{report.Decision="cooldown";return report,nil}
 if active==state.Promoted{report.Decision="already_correct";return report,nil}; if mode=="observe"{report.Decision="would_restore";if active{report.Decision="would_promote"};return report,nil}
 original,err:=rt.Account.Get(ctx);if err!=nil{return report,errors.New("account unavailable")}; if !active&&orderHash(original)!=state.PromotedOrder{report.Decision="manual_layout_changed";return report,nil}; moved,err:=sportsMove(original,active);if err!=nil{report.Decision="manual_layout_changed";return report,nil}; if !active&&orderHash(moved)!=state.BaseOrder{report.Decision="manual_layout_changed";return report,nil}
 latest,err:=rt.Account.Get(ctx);if err!=nil||!reflect.DeepEqual(latest,original){return report,errors.New("account changed concurrently")}; if rt.Account.BeforeReplace==nil||rt.Account.BeforeReplace(ctx,latest)!=nil{return report,errors.New("backup unavailable")}
 if active{state.BaseOrder=orderHash(original);state.PromotedOrder=orderHash(moved)}; state.Pending=true;if err=save();err!=nil{return report,err}; _=rt.Account.Set(ctx,moved); verified,err:=rt.Account.Get(ctx);if err!=nil||!reflect.DeepEqual(verified,moved){return report,errors.New("write outcome unknown; manual reconciliation required")}
 state.Pending=false;state.Promoted=active;if err=save();err!=nil{return report,err}; report.Promoted=active;report.Changed=true;report.Decision="restored";if active{report.Decision="promoted"};return report,nil
}


// static-only cleanup is the user's explicitly approved, fixed 15-catalog
// removal. It preserves the installed descriptors, transport URLs, resource
// declarations, order, and all non-target catalogs. No generic write endpoint.
func staticXperienceOnlyPlan(original []stremio.Descriptor) ([]stremio.Descriptor, int, error) {
 targets := map[string]map[[2]string]bool{
  "org.trakt.215c65f7": {
   {"movie","history"}:true, {"series","history"}:true,
   {"movie","watchlist"}:true, {"series","watchlist"}:true,
   {"movie","collection"}:true, {"series","collection"}:true,
   {"movie","recommendations"}:true, {"series","recommendations"}:true,
  },
  "com.stremio.torrentio.addon": {
   {"other","torrentio-torbox-torrents"}:true,
   {"other","torrentio-torbox-usenet"}:true,
   {"other","torrentio-torbox-webdl"}:true,
  },
  "stremio.addons.mediafusion|elfhostedrd.realdebrid": {
   {"movie","realdebrid_watchlist_movies"}:true,
   {"series","realdebrid_watchlist_series"}:true,
  },
  "com.porfanid.kickass": {{"movie","movie"}:true},
  "org.cinetorrent": {{"movie","top_movies"}:true},
 }
 out := append([]stremio.Descriptor(nil), original...)
 addonsSeen := map[string]bool{}
 removed := 0
 for i, d := range original {
  id := sportsID(d)
  wanted, ok := targets[id]
  if !ok {continue}
  if addonsSeen[id] {return nil,0,errors.New("duplicate target addon")}
  addonsSeen[id]=true
  var manifest map[string]json.RawMessage
  if json.Unmarshal(d.Manifest,&manifest)!=nil || manifest==nil {return nil,0,errors.New("invalid target manifest")}
  var rows []json.RawMessage
  if len(manifest["catalogs"])>0 && json.Unmarshal(manifest["catalogs"],&rows)!=nil {return nil,0,errors.New("invalid target catalogs")}
  kept:=make([]json.RawMessage,0,len(rows))
  seen:=map[[2]string]bool{}
  before:=removed
  for _, raw:=range rows {
   var row struct {Type string `json:"type"`; ID string `json:"id"`}
   if json.Unmarshal(raw,&row)!=nil || row.Type=="" || row.ID=="" {return nil,0,errors.New("invalid target catalog")}
   key:=[2]string{row.Type,row.ID}
   if wanted[key] {
    if seen[key] {return nil,0,errors.New("duplicate target catalog")}
    seen[key]=true
    removed++
   } else {kept=append(kept,raw)}
  }
  if removed!=before {
   b,e:=json.Marshal(kept);if e!=nil{return nil,0,e}
   manifest["catalogs"]=b
   b,e=json.Marshal(manifest);if e!=nil{return nil,0,e}
   out[i].Manifest=b
  }
 }
 if len(addonsSeen)!=len(targets) || (removed!=0 && removed!=15) {return nil,0,errors.New("approved static catalog baseline changed")}
 if orderHash(out)!=orderHash(original) {return nil,0,errors.New("unexpected addon order or transport change")}
 return out,removed,nil
}

// Caller holds the existing account synchronization lock; account mutation
// requires a saved backup, verified snapshot, and durable one-shot CAS claim.
func (rt Runtime) staticXperienceOnlyOnce(ctx context.Context) error {
 if !bridgeMode() || rt.Account.AuthKey=="" || rt.Store==nil {return errors.New("private authenticated bridge required")}
 guard:=&catalog.RedisStore{URL:rt.Store.URL,Token:rt.Store.Token,Key:rt.Store.Key+":static-xperience-only-v1"}
 raw,err:=guard.Load(ctx);if err!=nil{return err}
 if raw=="done" {return nil}
 if raw!="" {return errors.New("static cleanup needs reconciliation")}
 original,err:=rt.Account.Get(ctx);if err!=nil{return err}
 desired,removed,err:=staticXperienceOnlyPlan(original);if err!=nil{return err}
 _,state,_,visibility,err:=rt.readLayoutStores(ctx);if err!=nil{return err}
 view,err:=stremio.BuildHomeLayout(desired,state,visibility);if err!=nil{return err}
 visibleX,visibleSports:=0,0
 for _,a:=range view.Addons {for _,row:=range a.Rows {if !row.Visible{continue};switch a.ID {
 case sportsXperience:visibleX++
 case sportsAddon:if row.ID!="sports_live" || row.Type!="sport" {return errors.New("unexpected sports catalog")};visibleSports++
 default:return errors.New("unapproved visible static catalog remains")
 }}}
 if visibleX!=19 || visibleSports!=1 {return errors.New("unexpected Xperience or sports baseline")}
 if removed==0 {
  ok,e:=guard.CAS(ctx,"","done");if e!=nil||!ok{return errors.New("static cleanup guard unavailable")}
  fmt.Fprintln(os.Stderr,"static Xperience-only catalog layout already correct")
  return nil
 }
 latest,err:=rt.Account.Get(ctx);if err!=nil||!reflect.DeepEqual(latest,original){return errors.New("account changed during static cleanup preview")}
 if rt.Account.BeforeReplace==nil{return errors.New("account backup unavailable")}
 if err=rt.Account.BeforeReplace(ctx,latest);err!=nil{return errors.New("account backup failed")}
 digest,err:=json.Marshal(original);if err!=nil{return err};sum:=sha256.Sum256(digest)
 claimed:="started:"+hex.EncodeToString(sum[:])
 ok,err:=guard.CAS(ctx,"",claimed);if err!=nil||!ok{return errors.New("static cleanup guard unavailable")}
 _=rt.Account.Set(ctx,desired)
 verified,err:=rt.Account.Get(ctx);if err!=nil||!reflect.DeepEqual(verified,desired){return errors.New("static cleanup outcome unknown; backup retained")}
 ok,err=guard.CAS(ctx,claimed,"done");if err!=nil||!ok{return errors.New("static cleanup reconciliation required")}
 fmt.Fprintln(os.Stderr,"static Xperience-only cleanup: 15 catalog entries removed and verified")
 return nil
}
