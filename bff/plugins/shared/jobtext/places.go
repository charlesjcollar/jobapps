package jobtext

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
