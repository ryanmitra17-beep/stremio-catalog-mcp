package recommend

import (
 "bytes"
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "io"
 "net/http"
 "net/url"
 "os"
 "regexp"
 "sort"
 "strconv"
 "strings"
 "sync"
 "time"

 "golang.org/x/time/rate"
 "github.com/amxv/stremio-catalog-mcp/pkg/catalog"
)

const EmbeddingModel="@cf/baai/bge-small-en-v1.5"
var accountPattern=regexp.MustCompile(`^[a-fA-F0-9]{32}$`)
var httpClient=&http.Client{Timeout:7*time.Second,CheckRedirect:func(*http.Request,[]*http.Request)error{return errors.New("redirect not allowed")}}
var tmdbLimit=rate.NewLimiter(14,5)
type Client struct {tmdb,cf,account string}
func FromEnv() (*Client,error) {
 c:=&Client{strings.TrimSpace(os.Getenv("TMDB_READ_ACCESS_TOKEN")),strings.TrimSpace(os.Getenv("CURATOR_CF_AI_TOKEN")),strings.TrimSpace(os.Getenv("CURATOR_CF_ACCOUNT_ID"))}
 if c.tmdb==""||c.cf==""||!accountPattern.MatchString(c.account){return nil,errors.New("recommendation credentials not configured")}
 return c,nil
}
func request(ctx context.Context,method,endpoint,token string,body []byte,out any) error {
 req,e:=http.NewRequestWithContext(ctx,method,endpoint,bytes.NewReader(body));if e!=nil{return errors.New("invalid provider request")}
 req.Header.Set("Authorization","Bearer "+token)
 req.Header.Set("Accept","application/json");if method=="POST"{req.Header.Set("Content-Type","application/json")}
 resp,e:=httpClient.Do(req);if e!=nil{return errors.New("provider request failed")};defer resp.Body.Close()
 if resp.StatusCode!=200{return fmt.Errorf("provider returned HTTP %d",resp.StatusCode)}
 if e=json.NewDecoder(io.LimitReader(resp.Body,8<<20)).Decode(out);e!=nil{return errors.New("invalid provider response")}
 return nil
}
func mediaPath(kind string)string{if kind=="series"{return "tv"};return "movie"}
func (c *Client) get(ctx context.Context,path string,q url.Values,out any)error{
 if e:=tmdbLimit.Wait(ctx);e!=nil{return errors.New("metadata budget exhausted")}
 if q==nil{q=url.Values{}}
 q.Set("language","en-US")
 return request(ctx,"GET","https://api.themoviedb.org/3/"+path+"?"+q.Encode(),c.tmdb,nil,out)
}
func (c *Client) Find(ctx context.Context,kind,id string)(Title,error){
 if !catalog.ValidIMDbID(id)||!catalog.ValidType(kind){return Title{},errors.New("invalid title ID")}
 var res struct{Movies []Title `json:"movie_results"`; Series []Title `json:"tv_results"`}
 e:=c.get(ctx,"find/"+id,url.Values{"external_source":{"imdb_id"}},&res);if e!=nil{return Title{},e}
 rows:=res.Movies;if kind=="series"{rows=res.Series}
 if len(rows)!=1{return Title{},errors.New("unmatched title")}
 t:=rows[0];t.Kind=kind;t.IMDb=id;return t,nil
}
func (c *Client) Related(ctx context.Context,t Title)([]Title,error) {
 var res struct{Results []Title `json:"results"`}
 e:=c.get(ctx,mediaPath(t.Kind)+"/"+strconv.FormatInt(t.ID,10)+"/recommendations",nil,&res)
 if e!=nil{return nil,e}
 for i:=range res.Results{res.Results[i].Kind=t.Kind;res.Results[i].Related=true}
 return res.Results,nil
}
func (c *Client) Discover(ctx context.Context,kind string,genres []int,gems bool,now time.Time)([]Title,error){
 q:=url.Values{"include_adult":{"false"},"sort_by":{"popularity.desc"},"vote_count.gte":{"50"},"vote_average.gte":{"6.0"}}
 if kind=="movie"{q.Set("primary_release_date.lte",now.Format("2006-01-02"))}else{q.Set("first_air_date.lte",now.Format("2006-01-02"))}
 ids:=[]string{};for _,id:=range genres{ids=append(ids,strconv.Itoa(id))};if len(ids)>0{q.Set("with_genres",strings.Join(ids,"|"))}
 if gems{q.Set("sort_by","vote_average.desc");q.Set("vote_average.gte","7.0");q.Set("vote_count.gte","35");q.Set("vote_count.lte","1600")}
 var res struct{Results []Title `json:"results"`}
 e:=c.get(ctx,"discover/"+mediaPath(kind),q,&res);if e!=nil{return nil,e}
 for i:=range res.Results{res.Results[i].Kind=kind}
 return res.Results,nil
}
type person struct {ID int64 `json:"id"`;Order int `json:"order"`;Job string `json:"job"`}
func (c *Client) credits(ctx context.Context,t Title)([]int64,error){
 var credit struct{Cast []person `json:"cast"`; Crew []person `json:"crew"`}
 e:=c.get(ctx,mediaPath(t.Kind)+"/"+strconv.FormatInt(t.ID,10)+"/credits",nil,&credit);if e!=nil{return nil,e}
 ids:=[]int64{};seen:=map[int64]bool{}
 add:=func(id int64){if id>0&&!seen[id]{ids=append(ids,id);seen[id]=true}}
 for _,p:=range credit.Cast{if p.Order<4{add(p.ID)}}
 for _,p:=range credit.Crew{if p.Job=="Director"||p.Job=="Creator"||p.Job=="Executive Producer"{add(p.ID)}}
 return ids,nil
}
func (c *Client) personTitles(ctx context.Context,id int64)([]Title,error){
 type creditTitle struct{Title; MediaType string `json:"media_type"`}
 var res struct{Cast []creditTitle `json:"cast"`;Crew []creditTitle `json:"crew"`}
 e:=c.get(ctx,"person/"+strconv.FormatInt(id,10)+"/combined_credits",nil,&res);if e!=nil{return nil,e}
 out:=[]Title{}
 for _,v:=range append(res.Cast,res.Crew...){t:=v.Title;if v.MediaType=="movie"{t.Kind="movie"}else if v.MediaType=="tv"{t.Kind="series"}else{continue};t.Creator=true;out=append(out,t)}
 sort.SliceStable(out,func(i,j int)bool{return out[i].Popularity>out[j].Popularity})
 if len(out)>35{out=out[:35]};return out,nil
}
func (c *Client) ResolveIMDb(ctx context.Context,t Title)(Title,error){
 if catalog.ValidIMDbID(t.IMDb){return t,nil}
 var res struct{IMDb string `json:"imdb_id"`}
 e:=c.get(ctx,mediaPath(t.Kind)+"/"+strconv.FormatInt(t.ID,10)+"/external_ids",nil,&res)
 if e!=nil||!catalog.ValidIMDbID(res.IMDb){return Title{},errors.New("unresolved IMDb ID")}
 t.IMDb=res.IMDb;return t,nil
}
// Work on small parallel batches while respecting the shared provider limit.
func ForEach(n,workers int,fn func(int)){
 var wg sync.WaitGroup
 jobs:=make(chan int)
 for i:=0;i<min(n,workers);i++{wg.Add(1);go func(){defer wg.Done();for idx:=range jobs{fn(idx)}}()}
 for i:=0;i<n;i++{jobs<-i};close(jobs);wg.Wait()
}
// Pool enriches candidates using recent-item similarity, public genre discovery,
// critically rated less-popular titles and recurring actors/directors.
func (c *Client) Pool(ctx context.Context,seeds []Seed,trakt []Title,now time.Time)([]Title,error){
 if len(seeds)==0{return nil,errors.New("not enough confirmed watch activity")}
 chunks:=make([][]Title,len(seeds)+4)
 ForEach(len(seeds),5,func(i int){rows,e:=c.Related(ctx,seeds[i].Title);if e==nil{chunks[i]=rows}})
 for i,kind:=range []string{"movie","series"} {
  g:=Genres(seeds,kind);if len(g)==0{g=Genres(seeds,"")};if len(g)>2{g=g[:2]}
  for j:=0;j<2;j++{rows,e:=c.Discover(ctx,kind,g,j==1,now);if e==nil{chunks[len(seeds)+i*2+j]=rows}}
 }
 people:=make([][]int64,len(seeds))
 ForEach(len(seeds),5,func(i int){people[i],_=c.credits(ctx,seeds[i].Title)})
 counts:=map[int64]int{};for _,p:=range people{for _,id:=range p{counts[id]++}}
 ids:=[]int64{};for id,n:=range counts{if n>=2{ids=append(ids,id)}}
 sort.Slice(ids,func(i,j int)bool{if counts[ids[i]]==counts[ids[j]]{return ids[i]<ids[j]};return counts[ids[i]]>counts[ids[j]]})
 if len(ids)>3{ids=ids[:3]}
 creators:=make([][]Title,len(ids));ForEach(len(ids),3,func(i int){creators[i],_=c.personTitles(ctx,ids[i])})
 chunks=append(chunks,creators...);chunks=append(chunks,trakt)
 known:=map[string]bool{};for _,s:=range seeds{known[s.Title.Key()]=true}
 pool:=map[string]Title{}
 for _,chunk:=range chunks {for _,t:=range chunk {
  if !t.Eligible(now)||known[t.Key()]{continue}
  if old,ok:=pool[t.Key()];ok{
   t.Trakt=t.Trakt||old.Trakt;t.Related=t.Related||old.Related;t.Creator=t.Creator||old.Creator
   if t.IMDb==""{t.IMDb=old.IMDb};if t.Overview==""{t.Overview=old.Overview}
  };pool[t.Key()]=t
 }}
 out:=[]Title{}
 for _,kind:=range []string{"movie","series"}{
  rows:=[]Title{};for _,t:=range pool{if t.Kind==kind{rows=append(rows,t)}}
  sort.Slice(rows,func(i,j int)bool{
   priority:=func(t Title)float64{p:=t.Rating+0.12*float64(min(t.Votes,600))/600;if t.Related{p+=0.3};if t.Creator{p+=0.45};if t.Trakt{p+=0.65};return p}
   a,b:=priority(rows[i]),priority(rows[j]);if a==b{return rows[i].ID<rows[j].ID};return a>b
  })
  if len(rows)>75{rows=rows[:75]};out=append(out,rows...)
 }
 if len(out)<12{return nil,errors.New("insufficient verified recommendation candidates")}
 return out,nil
}
// Embed a shuffled-by-public-ID combined metadata set; no input marks which
// titles the account owner watched. Only public TMDB title/synopsis/genre
// descriptors enter Workers AI. No fallback to a paid provider.
func (c *Client) Embed(ctx context.Context,items []Title)error{
 sort.Slice(items,func(i,j int)bool{return items[i].Key()<items[j].Key()})
 const batch=24
 batches:=(len(items)+batch-1)/batch
 errs:=make([]error,batches)
 ForEach(batches,3,func(n int){
  i:=n*batch;end:=min(i+batch,len(items));texts:=[]string{}
  for _,t:=range items[i:end]{texts=append(texts,PublicText(t))}
  b,e:=json.Marshal(map[string]any{"text":texts,"pooling":"cls"});if e!=nil{errs[n]=e;return}
  var res struct{Success bool `json:"success"`;Result struct{Data [][]float64 `json:"data"`} `json:"result"`}
  e=request(ctx,"POST","https://api.cloudflare.com/client/v4/accounts/"+c.account+"/ai/run/"+EmbeddingModel,c.cf,b,&res)
  if e!=nil||!res.Success||len(res.Result.Data)!=len(texts){errs[n]=errors.New("AI embedding unavailable");return}
  for j,v:=range res.Result.Data{if len(v)!=384||Cosine(v,v)<0.99{errs[n]=errors.New("invalid AI embedding");return};items[i+j].Vector=v}
 })
 for _,e:=range errs{if e!=nil{return e}}
 return nil
}
