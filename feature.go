package main

// Feature is one geocodable place/POI/street. Timezone is filled at query
// time (search), not by the indexer.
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
	Alt        string            `json:"-"` // localized names + int_name, joined; searched, not shown
	Wikidata   string            `json:"-"` // Wikidata QID (e.g. Q243); joins prominence at build, not shown
	Timezone   string            `json:"timezone,omitempty"`
}
