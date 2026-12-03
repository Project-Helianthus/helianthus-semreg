package thermal

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestRoomSupportedModesUseIndependentQualifiedLists(t *testing.T) {
	validator := New().(semreg.GraphFactValidator)
	const room = "thermal.dimension.room"
	owner := semreg.GraphFactSubject{Disposition: semreg.GraphMember, Resolved: true, Dimension: room, Kind: "resource.room"}
	for _, test := range []struct {
		id, other semreg.DefinitionID
		tokens    [2]string
	}{
		{"thermal.room.mode_zone_supported", "thermal.room.mode_zone_cooling_supported", [2]string{"auto", "off"}},
		{"thermal.room.mode_zone_cooling_supported", "thermal.room.mode_zone_supported", [2]string{"eco", "on"}},
	} {
		t.Run(string(test.id), func(t *testing.T) {
			spec, found := findField(test.id)
			if !found || spec.dimension != room || spec.kind != semreg.ValueSymbols {
				t.Fatalf("supported room mode definition: %+v", spec)
			}
			key := validKey(spec)
			resource := "resource:room:office"
			key.Dimensions[0].Value = semreg.Value{Kind: semreg.ValueText, Text: &resource}
			value := semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{
				{Namespace: test.id, Token: test.tokens[0], Known: true},
				{Namespace: test.id, Token: test.tokens[1], Known: true},
			}}
			if err := validator.ValidateGraphFact(key, &value, owner); err != nil {
				t.Fatalf("room mode list: %v", err)
			}
			scalar := semreg.Value{Kind: semreg.ValueSymbol, Symbol: &value.Symbols[0]}
			requireID(t, validator.ValidateGraphFact(key, &scalar, owner), semreg.InvalidValue)
			foreign := value
			foreign.Symbols = []semreg.Symbol{
				{Namespace: test.other, Token: test.tokens[0], Known: true},
				{Namespace: test.other, Token: test.tokens[1], Known: true},
			}
			requireID(t, validator.ValidateGraphFact(key, &foreign, owner), semreg.InvalidValue)
			key.Dimensions[0].ID = zoneDimension
			requireID(t, validator.ValidateGraphFact(key, &value, owner), semreg.InvalidValue)
		})
	}
}
