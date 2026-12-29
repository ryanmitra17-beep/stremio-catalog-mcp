package server
import("testing";"time";"strconv")
func TestOfflineCapability(t *testing.T){now:=time.Now(); exp:=strconv.FormatInt(now.Add(time.Hour).Unix(),10); id:="tt1234567:1:2"; sig:=offlineMAC("key","series",id,exp);if !offlineValid("key","series",id,exp,sig,now)||offlineValid("key","series","tt1234567:1:3",exp,sig,now)||offlineValid("key","series",id,exp,sig,now.Add(2*time.Hour)){t.Fatal("invalid capability checks")}}
func TestOfflineEpisode(t *testing.T){_,re,ok:=offlineVideo("series","tt1234567:1:2");if !ok||!re.MatchString("Example.S01E02.1080p.mkv")||re.MatchString("Example.S01E020.mkv"){t.Fatal("episode filter")};if _,_,ok:=offlineVideo("series","tt1234567");ok{t.Fatal("series requires episode")}}
