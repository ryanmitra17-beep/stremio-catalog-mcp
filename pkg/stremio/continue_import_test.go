package stremio

import (
 "encoding/json"
 "testing"
 "time"
)

func TestContinueImportPrecedence(t *testing.T){
 now:=time.Date(2027,1,2,12,0,0,0,time.UTC)
 source:=now.Add(-time.Hour)
 meta:=MediaMetadata{ID:"tt1234567",Type:"series",Name:"Example",Episodes:[]Episode{
 {ID:"tt1234567:1:1",Season:1,Number:1,Released:"2020-01-01"},
 {ID:"tt1234567:1:2",Season:1,Number:2,Released:"2020-01-01"},
 {ID:"tt1234567:1:3",Season:1,Number:3,Released:"2020-01-01"},
 }}
 p:=ContinueImport{VideoID:"tt1234567:1:2",Percent:40,DurationMS:3000000,SourceAt:source}
 original:=`{"_id":"tt1234567","type":"series","name":"Example","removed":false,"temp":false,"_mtime":"2027-01-01T12:00:00Z","state":{"video_id":"tt1234567:1:1","duration":3000000,"timeOffset":50000,"lastWatched":"2027-01-01T12:00:00Z","timeWatched":50000,"overallTimeWatched":100000,"timesWatched":1,"flaggedWatched":0}}`
 r,e:=decodeHistoryRecord([]byte(original));if e!=nil{t.Fatal(e)}
 plan,e:=PlanContinueImport(&r,meta,p,now,true);if e!=nil{t.Fatal(e)}
 if plan.OffsetMS!=1200000||plan.VideoID!=p.VideoID{t.Fatal("later Trakt episode not accepted")}
 var state map[string]json.RawMessage
 if json.Unmarshal(plan.Item["state"],&state)!=nil||string(state["overallTimeWatched"])!="150000"||string(state["timesWatched"])!="1"{t.Fatal("local aggregate history lost")}
 r.State.VideoID="tt1234567:1:3"
 if _,e=PlanContinueImport(&r,meta,p,now,true);e==nil{t.Fatal("later Stremio episode overwritten")}
 r.State.VideoID=p.VideoID;r.State.TimeOffset=1500000;r.State.Duration=3000000
 if _,e=PlanContinueImport(&r,meta,p,now,true);e==nil{t.Fatal("later Stremio timestamp overwritten")}
 r.State.TimeOffset=100000;r.State.LastWatched=now.Format(time.RFC3339)
 if _,e=PlanContinueImport(&r,meta,p,now,true);e==nil{t.Fatal("newer local playback overwritten")}
 r.State.LastWatched="2027-01-01T12:00:00Z"
 flags,_:=encodeWatchedEpisodes([]bool{false,false,true},[]string{"tt1234567:1:1","tt1234567:1:2","tt1234567:1:3"})
 r.State.Watched=flags
 if _,e=PlanContinueImport(&r,meta,p,now,true);e==nil{t.Fatal("later completed episode overwritten")}
}

func TestTemporaryAndNextEpisode(t *testing.T){
 now:=time.Date(2027,1,2,12,0,0,0,time.UTC)
 m:=MediaMetadata{ID:"tt7654321",Type:"series",Name:"Example",Episodes:[]Episode{{ID:"tt7654321:2:4",Season:2,Number:4,Released:"2020-01-01"}}}
 p:=ContinueImport{VideoID:"tt7654321:2:4",SourceAt:now.Add(-time.Hour),Next:true}
 plan,e:=PlanContinueImport(nil,m,p,now,true);if e!=nil{t.Fatal(e)}
 if plan.OffsetMS!=1||plan.DurationMS!=0||plan.Snapshot!=nil||string(plan.Item["removed"])!="true"||string(plan.Item["temp"])!="true"{t.Fatal("temporary next episode invalid")}
 var state map[string]json.RawMessage
 if json.Unmarshal(plan.Item["state"],&state)!=nil||string(state["timeWatched"])!="0"||string(state["overallTimeWatched"])!="0"||string(state["timesWatched"])!="0"||string(state["flaggedWatched"])!="0"{t.Fatal("required new-state fields missing")}
 if _,e=PlanContinueImport(nil,m,p,now,false);e==nil{t.Fatal("temporary creation bypassed")}
 m.Episodes[0].Released="2030-01-01"
 if _,e=PlanContinueImport(nil,m,p,now,true);e==nil{t.Fatal("unreleased episode imported")}
}

func TestContinueMoviePreservesCompletion(t *testing.T){
 now:=time.Date(2027,1,2,12,0,0,0,time.UTC)
 meta:=MediaMetadata{ID:"tt2222222",Type:"movie",Name:"Example movie"}
 p:=ContinueImport{VideoID:meta.ID,Percent:50,DurationMS:6000000,SourceAt:now.Add(-time.Hour)}
 plan,e:=PlanContinueImport(nil,meta,p,now,true);if e!=nil||plan.OffsetMS!=3000000{t.Fatal("temporary movie mapping incorrect")}
 r,e:=decodeHistoryRecord([]byte(`{"_id":"tt2222222","type":"movie","removed":false,"temp":false,"state":{"timesWatched":1}}`));if e!=nil{t.Fatal(e)}
 if _,e=PlanContinueImport(&r,meta,p,now,true);e==nil{t.Fatal("watched movie overwritten")}
}
