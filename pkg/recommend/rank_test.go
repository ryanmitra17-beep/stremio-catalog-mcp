package recommend
import("testing";"time")
func TestSelectionExclusionAndStableCatalogs(t *testing.T){
 now:=time.Date(2026,12,29,0,0,0,0,time.UTC)
 seed:=Title{ID:1,Kind:"movie",IMDb:"tt0000001",MovieTitle:"seed",Genres:[]int{28},Vector:[]float64{1,0}}
 candidates:=[]Title{
 {ID:2,Kind:"movie",IMDb:"tt0000002",MovieTitle:"excluded",Released:"2020-01-01",Genres:[]int{28},Rating:8,Votes:100,PosterPath:"/x.jpg",Vector:[]float64{1,0}},
 {ID:3,Kind:"movie",IMDb:"tt0000003",MovieTitle:"eligible",Released:"2020-01-01",Genres:[]int{28},Rating:8,Votes:100,PosterPath:"/x.jpg",Vector:[]float64{1,0}},
 }
 rows:=Select([]Seed{{Title:seed,Weight:1}},candidates,map[string]bool{"tt0000002":true},now)
 if len(rows)!=10||rows[0].ID!="row_personal_movie_top"{t.Fatal("unstable catalog definitions")}
 count:=0;for _,r:=range rows{for _,v:=range r.Items{if v.ID!="tt0000003"{t.Fatal("unexpected recommendation")};count++}}
 if count!=1{t.Fatal("duplicate or missing recommendation")}
}
func TestPublicEmbeddingPayload(t *testing.T){
 a:=Title{MovieTitle:"public title",Kind:"movie",Overview:"public synopsis",IMDb:"tt0000001",Trakt:true}
 want:=PublicText(a);a.IMDb="tt0000009";a.Trakt=false;a.Related=true
 if PublicText(a)!=want{t.Fatal("private ranking signals leaked into AI payload")}
}
