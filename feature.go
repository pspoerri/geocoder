package main

import "strings"

// Feature is one geocodable place/POI/street. Timezone and PlaceName are filled
// at query time (search/reverse), not by the indexer.
type Feature struct {
	Name       string            `json:"name"`
	NameEn     string            `json:"name_en,omitempty"` // == Names["en"]; derived at query time
	Names      map[string]string `json:"names,omitempty"`   // every name:<lang> tag, lang -> value
	Type       string            `json:"type"`
	Lat        float64           `json:"lat"`
	Lon        float64           `json:"lon"`
	Importance float64           `json:"importance"`
	Country    string            `json:"country,omitempty"`
	Locality   string            `json:"locality,omitempty"`
	PlaceName  string            `json:"place_name,omitempty"` // "Name, Locality, Country"; built at query time
	Alt        string            `json:"-"`                    // localized names + int_name, joined; searched, not shown
	Wikidata   string            `json:"-"`                    // Wikidata QID (e.g. Q243); joins prominence at build, not shown
	Timezone   string            `json:"timezone,omitempty"`
}

// setPlaceName builds the human-readable "Name, Locality, Country" label shown
// to callers, dropping a locality that just repeats the name. Country is the
// 2-letter code we carry (no full-name table). Call after localize so it uses
// the displayed name. ponytail: comma-join, not a locale-aware address formatter.
func (f *Feature) setPlaceName() {
	parts := []string{f.Name}
	if f.Locality != "" && f.Locality != f.Name {
		parts = append(parts, f.Locality)
	}
	if f.Country != "" {
		parts = append(parts, f.Country)
	}
	f.PlaceName = strings.Join(parts, ", ")
}
