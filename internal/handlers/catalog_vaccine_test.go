package handlers

import "testing"

func TestCatalogVaccineTypes(t *testing.T) {
	for _, tc := range []struct {
		species, subtype string
		valid            bool
	}{
		{"dog", "Rabies", false}, {"cat", vacTypeKennel, false}, {"dog", vacTypeRabies, true}, {"cat", vacTypeComplex, true}, {"other", "", true},
	} {
		c := Catalog{Category: "vaccine", Species: tc.species, Subtype: tc.subtype}
		if got := c.validate(nil, "", "Preset"); (got == "") != tc.valid {
			t.Errorf("%+v: %s", tc, got)
		}
	}
}
