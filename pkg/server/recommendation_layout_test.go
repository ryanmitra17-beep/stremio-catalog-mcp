package server
import("encoding/json";"testing";"github.com/amxv/stremio-catalog-mcp/pkg/stremio")
func TestPersonalSportsRoundTrip(t *testing.T){
 makeAddon:=func(id string)stremio.Descriptor{b,_:=json.Marshal(map[string]string{"id":id});return stremio.Descriptor{Manifest:b,TransportURL:"https://example.invalid/"+id}}
 original:=[]stremio.Descriptor{makeAddon(stremio.AddonID),makeAddon(sportsXperience),makeAddon(sportsTrakt),makeAddon("another"),makeAddon(sportsAddon)}
 moved,e:=sportsMove(original,true);if e!=nil||sportsID(moved[0])!=sportsAddon||sportsID(moved[1])!=stremio.AddonID{t.Fatal("promotion does not preserve personal section")}
 restored,e:=sportsMove(moved,false);if e!=nil||orderHash(restored)!=orderHash(original){t.Fatal("restoration not lossless")}
}
