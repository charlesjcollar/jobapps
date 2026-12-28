// Package toast scans Toast's careers site (https://careers.toasttab.com),
// whose postings come from Greenhouse (board "toast"). A single request to
// Greenhouse's API returns every posting with its description; the careers
// site itself asks crawlers not to run searches (robots.txt), so it isn't
// used.
//
// Remote US roles say so in the location, in several spellings: "Remote, US",
// "Remote - US", "Remote USA", "Remote, United States"; Canadian ones say
// "Remote - Canada". Some postings list an office instead and say where the
// role can be held at the top of the description: "Location: Remote, US" or
// "Location(s): US (remote), Boston (hybrid), or New York (hybrid)". Pay is
// listed per geographic zone ("Zone A $159,000 — $254,000 USD", then B and
// C); all zones are saved.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package toast

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"jobapps/bff/plugins"
	"jobapps/bff/plugins/shared/greenhouse"
	"jobapps/bff/plugins/shared/jobtext"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

// Criteria decides which postings are kept. All checks must pass.
var Criteria = Filter{
	// Title must start with one of these (case-insensitive, whole words). A
	// team usually follows, e.g. "Senior Software Engineer, Backend".
	TitlePrefixes: []string{
		"Software Engineer",
		"Senior Software Engineer",
		"Sr. Software Engineer",
		"Software Developer",
		"Senior Software Developer",
		"Backend Software Engineer",
		"Senior Backend Software Engineer",
		"Back-End Software Engineer",
		"Senior Back-End Software Engineer",
		"Backend Engineer",
		"Senior Backend Engineer",
		"Full Stack Engineer",
		"Senior Full Stack Engineer",
		"Full-Stack Engineer",
		"Senior Full-Stack Engineer",
		"Full Stack Software Engineer",
		"Senior Full Stack Software Engineer",
		"Product Engineer",
		"Senior Product Engineer",
	},
	// Title must not contain any of these words or phrases (case-insensitive,
	// whole words: "Intern" doesn't match "Internal"). Frontend-only and
	// mobile app roles are skipped, as is contract work.
	TitleExcludes: []string{
		"Staff", "Principal", "Manager", "Security", "Intern", "in Test", "Quality",
		"Frontend", "Front-End", "Front End",
		"Android", "iOS", "Mobile",
		"Contract", "Contractor",
	},

	// The posting must be remote in one of these countries: its location says
	// Remote and names one ("Remote, US", "Remote - USA") or is just "Remote",
	// or the description's "Location:" line does ("US (remote)").
	Countries: []string{"United States", "US", "USA", "U.S."},

	// Drop postings asking for more years of experience than this. A range
	// counts by its lower end ("3-7 years" is 3). Kept when the description
	// doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Toast"
	board       = "toast"
)

func init() {
	plugins.Register("toast", New(greenhouse.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Toast postings.
type Plugin struct {
	client *greenhouse.Client
	filter Filter
}

func New(base string, w *web.Client, f Filter) *Plugin {
	return &Plugin{client: &greenhouse.Client{BaseURL: base, Board: board, Web: w}, filter: f}
}

func (p *Plugin) Name() string { return companyName }

func (p *Plugin) Scan(ctx context.Context) ([]store.NewJob, error) {
	log := scan.Logger(ctx)

	all, err := p.client.Jobs(ctx)
	if err != nil {
		return nil, err
	}

	// Saved postings missing from the full (unfiltered) list have come down.
	openIDs := make([]string, len(all))
	for i, j := range all {
		openIDs[i] = j.PostingID()
	}
	_, expireErr := scan.ExpireMissing(ctx, companyName, openIDs)

	var jobs []store.NewJob
	for _, j := range all {
		text := j.Text()
		if reason := p.filter.Check(j, text); reason != "" {
			log.Debug("rejected", "title", j.Title, "location", j.Location.Name, "reason", reason)
			continue
		}
		if strings.TrimSpace(text) == "" {
			log.Warn("posting has an empty description; can't check years of experience", "title", j.Title)
		}
		jobs = append(jobs, p.toJob(j, text))
		log.Debug("kept", "title", j.Title, "location", j.Location.Name)
	}
	log.Info("filtered postings", "postings", len(all), "kept", len(jobs))
	return jobs, expireErr
}

func (p *Plugin) toJob(j greenhouse.Job, text string) store.NewJob {
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(j.Title),
		PostingID:   j.PostingID(),
		Link:        j.AbsoluteURL,
	}
	if out.Link == "" {
		out.Link = "https://job-boards.greenhouse.io/" + board + "/jobs/" + j.PostingID()
	}
	if t, ok := j.Published(); ok {
		d := t.UTC()
		out.PostedDate = &d
	}
	// The location, or the description's "Location:" line when only that
	// says the role is remote ("Boston, MA" but "Location: Remote, US").
	loc := clean(j.Location.Name)
	if d := DescriptionLocation(text); !p.filter.remoteIn(loc) && p.filter.remoteIn(d) {
		loc = d
	}
	if loc != "" {
		out.Location = &loc
	}
	if s := Salary(text); s != "" {
		out.SalaryRange = &s
	}
	return out
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// zoneRe matches one pay zone: "Zone A $159,000 — $254,000 USD".
var zoneRe = regexp.MustCompile(`(?i)\bZone\s+([A-Z])\b\s*:?\s*(\$[^$]{1,20}\$\s*[\d,]+)`)

// Salary returns the pay zones, "Zone A: $159,000 – $254,000; Zone B:
// $138,000 – $221,000; Zone C: $125,000 – $200,000", or the first range in
// the text if there are no zones. "" if there's none.
func Salary(text string) string {
	var zones []string
	seen := map[string]bool{}
	for _, m := range zoneRe.FindAllStringSubmatch(text, -1) {
		zone := strings.ToUpper(m[1])
		if pay := jobtext.SalaryRange(m[2]); pay != "" && !seen[zone] {
			seen[zone] = true
			zones = append(zones, "Zone "+zone+": "+pay)
		}
	}
	if len(zones) > 0 {
		return strings.Join(zones, "; ")
	}
	return jobtext.SalaryRange(text)
}

// Filter holds the rules in Criteria.
type Filter struct {
	TitlePrefixes    []string
	TitleExcludes    []string
	Countries        []string
	MaxYearsRequired int
}

// Check returns why the posting was rejected, or "" to keep it. text is the
// description as plain text.
func (f Filter) Check(j greenhouse.Job, text string) string {
	title := clean(j.Title)
	if jobtext.StartsWithAnyWordFold(title, f.TitlePrefixes...) == "" {
		return "title doesn't start with an allowed title"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	if len(f.Countries) > 0 && !f.remoteIn(j.Location.Name) && !f.remoteIn(DescriptionLocation(text)) {
		return fmt.Sprintf("not remote in %s: location %q, description location %q", f.Countries[0], clean(j.Location.Name), DescriptionLocation(text))
	}
	if f.MaxYearsRequired > 0 {
		if years, sentence, ok := jobtext.YearsRequiredInLines(text); ok && years > f.MaxYearsRequired {
			if len(sentence) > 160 {
				sentence = sentence[:160] + "…"
			}
			return fmt.Sprintf("asks for %d+ years of experience: %q", years, sentence)
		}
	}
	return ""
}

// remoteRe matches a location that's remote: "Remote, US", "US (remote)".
var remoteRe = regexp.MustCompile(`(?i)\bremote\b`)

// onlyRemote matches a location that says nothing but "Remote".
var onlyRemote = regexp.MustCompile(`(?i)^\W*remote\W*$`)

// remoteIn reports whether a location is remote in one of Countries, or just
// "Remote". In a list of choices ("US (remote), Boston (hybrid), or New York
// (hybrid)") one choice must name both; otherwise the whole location must
// ("Remote, US", "Remote - USA").
func (f Filter) remoteIn(location string) bool {
	location = clean(location)
	if onlyRemote.MatchString(location) {
		return true
	}
	remoteHere := func(s string) bool {
		return remoteRe.MatchString(s) && jobtext.ContainsAnyWordFold(s, f.Countries...) != ""
	}
	for _, choice := range choiceSep.Split(location, -1) {
		if remoteHere(choice) {
			return true
		}
	}
	return !inPersonChoice.MatchString(location) && remoteHere(location)
}

var (
	// choiceSep splits a list of locations.
	choiceSep = regexp.MustCompile(`(?i)[;,]|\bor\b`)
	// inPersonChoice marks a list with in-person choices: "Boston (hybrid)".
	inPersonChoice = regexp.MustCompile(`(?i)\((?:hybrid|on-?site|in[- ]office)\)`)
)

// descriptionLocation matches the "Location:" or "Location(s):" line at the
// top of a description, with the value on the same line or the next.
var descriptionLocation = regexp.MustCompile(`(?im)^[ \t]*Locations?(?:\(s\))?[ \t]*:[ \t]*(?:\n[ \t]*)?([^\n]+)`)

// DescriptionLocation returns the description's "Location:" line, or "".
func DescriptionLocation(text string) string {
	if m := descriptionLocation.FindStringSubmatch(text); m != nil {
		return clean(m[1])
	}
	return ""
}
