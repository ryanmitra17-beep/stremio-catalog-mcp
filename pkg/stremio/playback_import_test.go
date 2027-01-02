package stremio

import (
 "encoding/json"
 "testing"
 "time"
)

func TestPlanExistingEpisodePlayback(t *testing.T) {
 now:=time.Date(2027,1,2,12,0,0,0,time.UTC)
 paused:=now.Add(-time.Hour)
 meta:=MediaMetadata{ID:"tt1196946",Type:"series",Episodes:[]Episode{{ID:"tt1196946:4:11",Season:4,Number:11},{ID:"tt1196946:4:12",Season:4,Number:12}}}
 original:=`{"_id":"tt1196946","type":"series","name":"Example","removed":false,"temp":false,"_mtime":"2027-01-01T12:00:00Z","custom":"keep","state":{"video_id":"tt1196946:4:11","duration":2400000,"timeOffset":10000,"lastWatched":"2027-01-01T12:00:00Z","timesWatched":2,"custom":"keep"}}`
 record,err:=decodeHistoryRecord([]byte(original))
 if err!=nil{t.Fatal(err)}
 p,err:=PlanExistingEpisodePlayback(&record,meta,"tt1196946:4:11",47.4,2500000,paused,now)
 if err!=nil{t.Fatal(err)}
 if p.OffsetMS!=1137600||p.DurationMS!=2400000{t.Fatalf("wrong offset or duration: %d %d",p.OffsetMS,p.DurationMS)}
 if string(p.Snapshot["custom"])!=`"keep"`||string(p.Item["custom"])!=`"keep"`{t.Fatal("metadata lost")}
 var state map[string]json.RawMessage
 if json.Unmarshal(p.Item["state"],&state)!=nil||string(state["custom"])!=`"keep"`||string(state["timesWatched"])!="2"||string(state["timeOffset"])!="1137600"{t.Fatal("watch state not preserved or offset incorrect")}
 record.State.VideoID="tt1196946:4:12"
 if _,err:=PlanExistingEpisodePlayback(&record,meta,"tt1196946:4:11",47.4,2500000,paused,now);err==nil{t.Fatal("another active episode overwritten")}
 record.State.VideoID="tt1196946:4:11";record.State.LastWatched=now.Format(time.RFC3339)
 if _,err:=PlanExistingEpisodePlayback(&record,meta,"tt1196946:4:11",47.4,2500000,paused,now);err==nil{t.Fatal("newer playback overwritten")}
 if _,err:=PlanExistingEpisodePlayback(nil,meta,"tt1196946:4:11",47.4,2500000,paused,now);err==nil{t.Fatal("absent library record created")}
 record.State.LastWatched="2027-01-01T12:00:00Z"
 flags,_:=encodeWatchedEpisodes([]bool{true,false},[]string{"tt1196946:4:11","tt1196946:4:12"})
 record.State.Watched=flags
 if _,err:=PlanExistingEpisodePlayback(&record,meta,"tt1196946:4:11",47.4,2500000,paused,now);err==nil{t.Fatal("completed episode overwritten")}
}
