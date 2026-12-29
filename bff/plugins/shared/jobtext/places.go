package jobtext

import (
	"regexp"
	"strings"
)

// USPlaces are the names that mark a location as being in the United States:
// the country's own names, the 50 states, and Washington, D.C. Match them as
// whole words (ContainsAnyWordFold), e.g. on Okta's "Oregon Remote" offices.
var USPlaces = []string{
	"United States", "USA", "US", "U.S",
	"Alabama", "Alaska", "Arizona", "Arkansas", "California", "Colorado", "Connecticut", "Delaware",
	"Florida", "Georgia", "Hawaii", "Idaho", "Illinois", "Indiana", "Iowa", "Kansas", "Kentucky",
	"Louisiana", "Maine", "Maryland", "Massachusetts", "Michigan", "Minnesota", "Mississippi",
	"Missouri", "Montana", "Nebraska", "Nevada", "New Hampshire", "New Jersey", "New Mexico",
	"New York", "North Carolina", "North Dakota", "Ohio", "Oklahoma", "Oregon", "Pennsylvania",
	"Rhode Island", "South Carolina", "South Dakota", "Tennessee", "Texas", "Utah", "Vermont",
	"Virginia", "Washington", "West Virginia", "Wisconsin", "Wyoming", "District of Columbia",
	"D.C", "DC", // no trailing "." so whole-word matching works
}

// usStateCode matches a US state's postal code after a comma, as in "City,
// ST": "Seattle, WA", "New York, NY (HQ)". Canadian provinces ("Toronto, ON")
// don't match.
var usStateCode = regexp.MustCompile(`,\s*(?:A[KLRZ]|C[AOT]|D[CE]|FL|GA|HI|I[ADLN]|K[SY]|LA|M[ADEINOST]|N[CDEHJMVY]|O[HKR]|PA|RI|S[CD]|T[NX]|UT|V[AT]|W[AIVY])\b`)

// NamesUSStateCode reports whether a location names a US state by its postal
// code after a comma ("Seattle, WA").
func NamesUSStateCode(location string) bool { return usStateCode.MatchString(location) }

var usStateCodeOnly = regexp.MustCompile(`^(?:A[KLRZ]|C[AOT]|D[CE]|FL|GA|HI|I[ADLN]|K[SY]|LA|M[ADEINOST]|N[CDEHJMVY]|O[HKR]|PA|RI|S[CD]|T[NX]|UT|V[AT]|W[AIVY])$`)

// IsUSStateCode reports whether s is a US state's postal code ("CA", "DC").
func IsUSStateCode(s string) bool {
	return usStateCodeOnly.MatchString(strings.ToUpper(strings.TrimSpace(s)))
}
