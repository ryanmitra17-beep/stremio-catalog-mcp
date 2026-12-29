// Package recommend ranks public movie and television metadata against a private
// taste profile. Playback history is never sent to the embedding API.
package recommend

import (
 "math"
 "sort"
 "strconv"
 "strings"
 "time"

 "github.com/amxv/stremio-catalog-mcp/pkg/catalog"
)

// Title contains only public title metadata. Origin flags are private ranking signals.
type Title struct {
 ID int64 `json:"id"`
 Name string `json:"name"`
 MovieTitle string `json:"title"`
 Overview string `json:"overview"`
 PosterPath string `json:"poster_path"`
 Released string `json:"release_date"`
 FirstAir string `json:"first_air_date"`
 Genres []int `json:"genre_ids"`
 Rating float64 `json:"vote_average"`
 Votes int `json:"vote_count"`
 Popularity float64 `json:"popularity"`
 Adult bool `json:"adult"`
 Kind string `json:"-"`
 IMDb string `json:"-"`
 Vector []float64 `json:"-"`
 Related bool `json:"-"`
 Trakt bool `json:"-"`
 Creator bool `json:"-"`
}
func (t Title) Label() string { if t.Kind=="movie" {return t.MovieTitle}; return t.Name }
func (t Title) Date() string {if t.Kind=="movie"{return t.Released};return t.FirstAir}
func (t Title) Key() string {return t.Kind+":"+strconv.FormatInt(t.ID,10)}
func (t Title) Eligible(now time.Time) bool {
 date,e:=time.Parse("2006-01-02",t.Date())
 return e==nil && !date.After(now) && !t.Adult && t.ID>0 && strings.TrimSpace(t.Label())!="" && t.PosterPath!="" && strings.HasPrefix(t.PosterPath,"/") && !strings.ContainsAny(t.PosterPath,"?#\\ ") && t.Rating>=5.5 && t.Votes>=10
}

type Seed struct { Title Title; Weight float64 }
type Ranked struct { Title Title; Score, Recent, Genre float64 }
var genreNames=map[int]string{28:"Action",12:"Adventure",16:"Animation",35:"Comedy",80:"Crime",99:"Documentary",18:"Drama",10751:"Family",14:"Fantasy",36:"History",27:"Horror",10402:"Music",9648:"Mystery",10749:"Romance",878:"Science Fiction",10770:"TV Movie",53:"Thriller",10752:"War",37:"Western",10759:"Action & Adventure",10762:"Kids",10763:"News",10764:"Reality",10765:"Sci-Fi & Fantasy",10766:"Soap",10767:"Talk",10768:"War & Politics"}

func genreLabel(ids []int) string {
 names:=[]string{}
 for _,id:=range ids {if n:=genreNames[id];n!=""{names=append(names,n)}}
 return strings.Join(names,", ")
}
func PublicText(t Title) string {
 // No account IDs, playback timestamps, watched flags, rating by the user,
 // row purpose or authorization material may enter this payload.
 desc:=[]rune(t.Overview);if len(desc)>1250 {desc=desc[:1250]}
 return t.Label()+"; genres: "+genreLabel(t.Genres)+"; synopsis: "+string(desc)
}
func Cosine(a,b []float64) float64 {
 if len(a)==0||len(a)!=len(b){return 0}
 var dot,aa,bb float64
 for i,x:=range a {y:=b[i];if math.IsNaN(x)||math.IsNaN(y)||math.IsInf(x,0)||math.IsInf(y,0){return 0};dot+=x*y;aa+=x*x;bb+=y*y}
 if aa==0||bb==0{return 0};return math.Max(-1,math.Min(1,dot/math.Sqrt(aa*bb)))
}
func Genres(seeds []Seed,kind string) []int {
 weights:=map[int]float64{}
 for _,s:=range seeds {if kind!=""&&kind!=s.Title.Kind{continue};for _,g:=range s.Title.Genres{weights[g]+=s.Weight}}
 ids:=make([]int,0,len(weights));for g:=range weights{ids=append(ids,g)}
 sort.Slice(ids,func(i,j int)bool{if weights[ids[i]]==weights[ids[j]]{return ids[i]<ids[j]};return weights[ids[i]]>weights[ids[j]]})
 return ids
}
func Score(t Title,seeds []Seed) Ranked {
 var weighted,weights,peak float64
 g:=Genres(seeds,t.Kind);if len(g)==0{g=Genres(seeds,"")};if len(g)>4{g=g[:4]}
 genre:=0.0
 for i,id:=range g {for _,v:=range t.Genres{if v==id{genre+=1/float64(i+1);break}}}
 genre=math.Min(genre,1.5)/1.5
 for _,s:=range seeds {
  weight:=s.Weight;if s.Title.Kind!=t.Kind{weight*=0.55}
  sim:=math.Max(0,Cosine(t.Vector,s.Title.Vector))
  weighted+=weight*sim;weights+=weight
  // Most recent seeds are given more influence but older taste isn't discarded.
  if sim*math.Min(1,s.Weight)>peak{peak=sim*math.Min(1,s.Weight)}
 }
 if weights>0{weighted/=weights}
 quality:=math.Max(0,math.Min(1,(t.Rating-5.5)/4.5))
 confidence:=math.Min(1,math.Log1p(float64(t.Votes))/math.Log(2001))
 score:=0.52*weighted+0.28*peak+0.12*genre+0.06*quality+0.02*confidence
 if t.Related{score+=0.025};if t.Trakt{score+=0.045};if t.Creator{score+=0.02}
 return Ranked{Title:t,Score:score,Recent:peak,Genre:genre}
}
type spec struct {ID,Name string}
var specs=[]spec{{"top","Top Picks for You"},{"recent","Because You Watched"},{"genre","Your Favourite Genres"},{"gems","Hidden Gems for You"},{"creators","From Your Favourite Creators"}}

// Select uses stable rows, no duplicates across the personalised section, and
// excludes all activity-confirmed Stremio titles. This is private content-based
// semantic ranking, not a population-wide Netflix-style collaborative model.
func Select(seeds []Seed, candidates []Title, excluded map[string]bool, now time.Time) []catalog.Row {
 rows:=[]catalog.Row{}
 used:=map[string]bool{}
 for _,s:=range seeds{if s.Title.IMDb!=""{used[s.Title.IMDb]=true}}
 for _,kind:=range []string{"movie","series"} {
  scored:=[]Ranked{}
  for _,t:=range candidates {if t.Kind!=kind||!t.Eligible(now)||!catalog.ValidIMDbID(t.IMDb)||excluded[t.IMDb]||used[t.IMDb]||len(t.Vector)==0{continue};scored=append(scored,Score(t,seeds))}
  for _,sp:=range specs {
   available:=append([]Ranked(nil),scored...)
   rank:=func(r Ranked)float64{switch sp.ID{
   case "recent":return 0.65*r.Recent+0.35*r.Score
   case "genre":return 0.55*r.Genre+0.45*r.Score
   case "gems":return r.Score+0.12*(r.Title.Rating/10)-0.025*math.Log1p(r.Title.Popularity)
   case "creators":return r.Score
   };return r.Score}
   sort.SliceStable(available,func(i,j int)bool{a,b:=rank(available[i]),rank(available[j]);if a==b{return available[i].Title.ID<available[j].Title.ID};return a>b})
   row:=catalog.Row{ID:"row_personal_"+kind+"_"+sp.ID,Name:sp.Name,Type:kind,Items:[]catalog.Item{}}
   for _,r:=range available{
    t:=r.Title
    if used[t.IMDb]||excluded[t.IMDb]||r.Score<0.15{continue}
    if sp.ID=="recent"&&r.Recent<0.45{continue}
    if sp.ID=="genre"&&r.Genre==0{continue}
    if sp.ID=="gems"&&(t.Rating<7||t.Popularity>80||t.Votes<35){continue}
    if sp.ID=="creators"&&!t.Creator{continue}
    year:=0; if d,e:=time.Parse("2006-01-02",t.Date());e==nil{year=d.Year()}
    row.Items=append(row.Items,catalog.Item{ID:t.IMDb,Type:kind,Title:t.Label(),Year:year,Poster:"https://image.tmdb.org/t/p/w342"+t.PosterPath})
    used[t.IMDb]=true
    if len(row.Items)>=12{break}
   }
   // Keep stable IDs; an empty catalog returns no posters rather than filler.
   rows=append(rows,row)
  }
 }
 // Always lead with the paired Top Picks rows; then interleave the others.
 sort.SliceStable(rows,func(i,j int)bool{
  ord:=func(row catalog.Row)int{for k,sp:=range specs{if strings.HasSuffix(row.ID,"_"+sp.ID){return k}};return 99}
  x,y:=ord(rows[i]),ord(rows[j]);if x!=y{return x<y};return rows[i].Type<rows[j].Type
 })
 return rows
}
