package main

import (
	"slices"
	"strings"
)

// catWords maps a query word (folded: lowercase, no diacritics) to the OSM
// category values it means, as the build stores them in the cat column
// (category()). Only whole words count: "bibliothek meilen" finds every
// amenity=library in Meilen, whatever it is called. English values that are
// single words map to themselves (added in init). ponytail: a hand-picked
// de/fr/it/en table drawn from the most common values in Switzerland; grow
// it when the empty-search metric points at a missing word. Query-side, so
// adding words needs no rebuild.
var catWords = map[string][]string{
	// education
	"bibliothek": {"library"}, "bibliotheque": {"library"}, "biblioteca": {"library"}, "bucherei": {"library"},
	"schule": {"school"}, "schulhaus": {"school"}, "schulanlage": {"school"}, "primarschule": {"school"},
	"sekundarschule": {"school"}, "oberstufe": {"school"}, "kantonsschule": {"school"}, "gymnasium": {"school"},
	"ecole": {"school"}, "scuola": {"school"},
	"kindergarten": {"kindergarten"}, "chindsgi": {"kindergarten"}, "asilo": {"kindergarten"},
	"kita": {"childcare"}, "krippe": {"childcare"}, "creche": {"childcare"}, "garderie": {"childcare"},
	"universitat": {"university"}, "universite": {"university"}, "universita": {"university"}, "uni": {"university"},
	"hochschule": {"university", "college"}, "fachhochschule": {"college"},
	// food and drink
	"restaurant": {"restaurant"}, "ristorante": {"restaurant"}, "beiz": {"restaurant", "pub"}, "gasthaus": {"restaurant"},
	"gasthof": {"restaurant", "hotel"}, "wirtschaft": {"restaurant"},
	"kaffee": {"cafe"}, "caffe": {"cafe"},
	"imbiss": {"fast food"}, "takeaway": {"fast food"},
	"bar": {"bar", "pub"}, "kneipe": {"pub"},
	"glace": {"ice cream"}, "gelateria": {"ice cream"},
	// shops
	"supermarkt": {"supermarket"}, "supermarche": {"supermarket"}, "supermercato": {"supermarket"},
	"laden": {"convenience"}, "lebensmittel": {"convenience", "supermarket"},
	"backerei": {"bakery"}, "beck": {"bakery"}, "boulangerie": {"bakery"}, "panetteria": {"bakery"}, "panificio": {"bakery"},
	"metzgerei": {"butcher"}, "metzger": {"butcher"}, "boucherie": {"butcher"}, "macelleria": {"butcher"},
	"apotheke": {"pharmacy"}, "pharmacie": {"pharmacy"}, "farmacia": {"pharmacy"},
	"drogerie": {"chemist"}, "droguerie": {"chemist"},
	"coiffeur": {"hairdresser"}, "friseur": {"hairdresser"}, "frisor": {"hairdresser"}, "parrucchiere": {"hairdresser"},
	"buchhandlung": {"books"}, "librairie": {"books"}, "libreria": {"books"}, "bookshop": {"books"}, "bookstore": {"books"},
	"blumen": {"florist"}, "blumenladen": {"florist"}, "fleuriste": {"florist"}, "fiorista": {"florist"},
	"optiker": {"optician"}, "opticien": {"optician"}, "ottico": {"optician"},
	"kiosque": {"kiosk"}, "chiosco": {"kiosk"},
	"kase": {"cheese"}, "kaserei": {"cheese"}, "fromagerie": {"cheese"}, "caseificio": {"cheese"},
	"wein": {"wine"}, "weinhandlung": {"wine"}, "vinotheque": {"wine"}, "enoteca": {"wine"},
	"schuhe": {"shoes"}, "chaussures": {"shoes"}, "scarpe": {"shoes"},
	"velo": {"bicycle"}, "fahrrad": {"bicycle"}, "velomech": {"bicycle"},
	"kleider": {"clothes"}, "mode": {"clothes"}, "vetements": {"clothes"}, "abbigliamento": {"clothes"},
	"markt": {"marketplace"}, "marche": {"marketplace"}, "mercato": {"marketplace"},
	// health
	"arzt": {"doctors"}, "arztpraxis": {"doctors"}, "hausarzt": {"doctors"}, "praxis": {"doctors"},
	"medecin": {"doctors"}, "medico": {"doctors"}, "doctor": {"doctors"},
	"zahnarzt": {"dentist"}, "dentiste": {"dentist"}, "dentista": {"dentist"},
	"spital": {"hospital"}, "krankenhaus": {"hospital"}, "hopital": {"hospital"}, "ospedale": {"hospital"},
	"klinik": {"clinic", "hospital"}, "clinique": {"clinic", "hospital"}, "clinica": {"clinic", "hospital"},
	"tierarzt": {"veterinary"}, "veterinaire": {"veterinary"}, "veterinario": {"veterinary"}, "vet": {"veterinary"},
	"altersheim": {"social facility"}, "pflegeheim": {"social facility", "nursing home"}, "seniorenheim": {"social facility"},
	// money, post, public services
	"banque": {"bank"}, "banca": {"bank"},
	"bancomat": {"atm"}, "geldautomat": {"atm"},
	"post": {"post office"}, "poste": {"post office"}, "posta": {"post office"},
	"polizei": {"police"}, "polizia": {"police"},
	"feuerwehr": {"fire station"}, "pompiers": {"fire station"}, "pompieri": {"fire station"},
	"gemeindehaus": {"townhall"}, "rathaus": {"townhall"}, "stadthaus": {"townhall"}, "gemeindeverwaltung": {"townhall"},
	"mairie": {"townhall"}, "municipio": {"townhall"},
	"gemeinschaftszentrum": {"community centre"}, "quartierzentrum": {"community centre"}, "gz": {"community centre"},
	"recycling": {"recycling"}, "entsorgung": {"recycling"}, "sammelstelle": {"recycling"},
	"toilette": {"toilets"}, "wc": {"toilets"}, "toilet": {"toilets"},
	// worship, culture, sights
	"kirche": {"place of worship"}, "church": {"place of worship"}, "eglise": {"place of worship"}, "chiesa": {"place of worship"},
	"kapelle": {"place of worship"}, "chapel": {"place of worship"}, "chapelle": {"place of worship"}, "cappella": {"place of worship"},
	"moschee": {"place of worship"}, "mosque": {"place of worship"}, "synagoge": {"place of worship"}, "synagogue": {"place of worship"},
	"tempel": {"place of worship"}, "temple": {"place of worship"},
	"musee": {"museum"}, "museo": {"museum"},
	"theater": {"theatre"}, "teatro": {"theatre"},
	"kino":    {"cinema"},
	"schloss": {"castle"}, "burg": {"castle"}, "chateau": {"castle"}, "castello": {"castle"},
	"aussichtspunkt": {"viewpoint"}, "aussicht": {"viewpoint"}, "belvedere": {"viewpoint"},
	"brunnen": {"fountain", "drinking water"}, "fontaine": {"fountain", "drinking water"}, "fontana": {"fountain", "drinking water"},
	"denkmal": {"memorial", "monument"},
	// transport, travel, leisure
	"bahnhof": {"station"}, "gare": {"station"}, "stazione": {"station"},
	"haltestelle": {"stop", "halt", "tram stop"},
	"tankstelle":  {"fuel"}, "benzina": {"fuel"},
	"parkplatz": {"parking"}, "parkhaus": {"parking"}, "parcheggio": {"parking"},
	"garage": {"car repair"}, "autowerkstatt": {"car repair"},
	"schiffstation": {"ferry terminal"}, "schiffsteg": {"ferry terminal"}, "debarcadere": {"ferry terminal"}, "imbarcadero": {"ferry terminal"},
	"albergo": {"hotel"},
	"camping": {"camp site"}, "campingplatz": {"camp site"}, "campeggio": {"camp site"},
	"hutte": {"alpine hut"}, "cabane": {"alpine hut"}, "capanna": {"alpine hut"},
	"spielplatz": {"playground"},
	"schwimmbad": {"swimming pool", "sports centre"}, "hallenbad": {"swimming pool", "sports centre"}, "freibad": {"swimming pool"},
	"badi": {"swimming pool"}, "piscine": {"swimming pool"}, "piscina": {"swimming pool"},
	"sportzentrum": {"sports centre"}, "sporthalle": {"sports centre"}, "turnhalle": {"sports centre"},
	"fitness": {"fitness centre"}, "fitnesscenter": {"fitness centre"}, "gym": {"fitness centre"},
	"sportplatz": {"pitch"}, "fussballplatz": {"pitch"},
	"tierpark": {"zoo"},
}

func init() {
	// The single-word English values match themselves ("library meilen").
	var english []string
	for _, vals := range catWords {
		for _, v := range vals {
			if !strings.Contains(v, " ") {
				english = append(english, v)
			}
		}
	}
	for _, v := range english {
		if !slices.Contains(catWords[v], v) {
			catWords[v] = append(catWords[v], v)
		}
	}
}

// catValues is the category values a whole query word names ("bibliothek"
// → library), also through its ae/oe/ue spelling ("baeckerei").
func catValues(tok string) []string {
	if v := catWords[foldName(tok)]; v != nil {
		return v
	}
	return catWords[foldName(unUmlaut(tok))]
}
