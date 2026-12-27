// Package duckduckgo scans DuckDuckGo's hiring page
// (https://duckduckgo.com/hiring), whose postings come from Ashby (board
// "duck-duck-go"). A single request returns every posting with its
// description.
//
// DuckDuckGo is remote-first. A posting's location is either a country
// ("USA (Remote)", "United States (Remote)") or just "Remote", which lists
// the countries it hires in (often 30 or so) as secondary locations, or none
// at all; both are kept. Pay is one figure per level and region, listed in
// the description's COMPENSATION section ("- United States: $239,033 USD");
// the Ashby compensation field doesn't always match it, so the description's
// US figure is saved.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package duckduckgo

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"jobapps/bff/plugins"
	"jobapps/bff/plugins/shared/ashby"
	"jobapps/bff/plugins/shared/jobtext"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

// Criteria decides which postings are kept. All checks must pass.
var Criteria = Filter{
	// Title must start with one of these (case-insensitive, whole words). A
	// team or focus may follow, e.g. "Senior Backend Engineer, Example".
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
		"Back-End Engineer",
		"Senior Back-End Engineer",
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
		"Contract", "Contractor", "Freelance",
	},

	// The posting's workplace type must be one of these ("Remote", "Hybrid",
	// "OnSite"), and its employment type one of EmploymentTypes ("FullTime",
	// "PartTime", "Contract", ...).
	WorkplaceTypes:  []string{"Remote"},
	EmploymentTypes: []string{"FullTime"},

	// One of the posting's locations must name one of these (whole words;
	// "non-US" doesn't count), or the posting must be just "Remote" with no
	// countries listed. A "Remote" posting that lists countries must list
	// the US ("USA (Remote)").
	Places: jobtext.USPlaces,

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "DuckDuckGo"
	board       = "duck-duck-go"
)

func init() {
	plugins.Register("duckduckgo", New(ashby.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans DuckDuckGo postings.
type Plugin struct {
	client *ashby.Client
	filter Filter
}

func New(base string, w *web.Client, f Filter) *Plugin {
	return &Plugin{client: &ashby.Client{BaseURL: base, Board: board, Web: w}, filter: f}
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
		openIDs[i] = j.ID
	}
	_, expireErr := scan.ExpireMissing(ctx, companyName, openIDs)

	var jobs []store.NewJob
	for _, j := range all {
		text := j.Text()
		if reason := p.filter.Check(j, text); reason != "" {
			log.Debug("rejected", "title", j.Title, "location", j.Location, "reason", reason)
			continue
		}
		if strings.TrimSpace(text) == "" {
			log.Warn("posting has an empty description; can't check years of experience", "title", j.Title)
		}
		jobs = append(jobs, toJob(j, text))
		log.Debug("kept", "title", j.Title, "location", j.Location)
	}
	log.Info("filtered postings", "postings", len(all), "kept", len(jobs))
	return jobs, expireErr
}

func toJob(j ashby.Job, text string) store.NewJob {
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(j.Title),
		PostingID:   j.ID,
		Link:        j.JobURL,
	}
	if out.Link == "" {
		out.Link = "https://jobs.ashbyhq.com/" + board + "/" + j.ID
	}
	if t, ok := j.Published(); ok {
		d := t.UTC()
		out.PostedDate = &d
	}
	// The primary location: "USA (Remote)", or "Remote" for roles open in
	// every country DuckDuckGo hires in (the secondary locations list them).
	if loc := clean(j.Location); loc != "" {
		out.Location = &loc
	}
	if s := Salary(j, text); s != "" {
		out.SalaryRange = &s
	}
	return out
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// usPayRe matches the description's US pay line: "- United States: $239,033
// USD", or a range "United States: $180,000 - $220,000 USD".
var usPayRe = regexp.MustCompile(`(?i)\b(?:United States|USA|US)\s*:\s*\$\s*(\d[\d,]*)(?:\s*(?:-|–|—|to)\s*\$?\s*(\d[\d,]*))?`)

// Salary returns the posting's US pay: "$239,033" from the description, a
// range if it gives one, or the Ashby compensation field when the
// description has no US line. "" if neither lists one.
func Salary(j ashby.Job, text string) string {
	if m := usPayRe.FindStringSubmatch(text); m != nil {
		lo, errLo := strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
		hi, errHi := strconv.Atoi(strings.ReplaceAll(m[2], ",", ""))
		switch {
		case errLo != nil:
		case errHi != nil || hi <= lo:
			return dollars(lo)
		default:
			return jobtext.DollarRange(lo, hi)
		}
	}
	s := j.SalaryRange("USD")
	// Ashby gives a single figure as an equal min and max: "$190,500 – $190,500".
	if lo, hi, ok := strings.Cut(s, " – "); ok && lo == hi {
		return lo
	}
	return s
}

// dollars formats n as "$239,033".
func dollars(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return "$" + s
}

// Filter holds the rules in Criteria.
type Filter struct {
	TitlePrefixes    []string
	TitleExcludes    []string
	WorkplaceTypes   []string
	EmploymentTypes  []string
	Places           []string
	MaxYearsRequired int
}

// Check returns why the posting was rejected, or "" to keep it. text is the
// description as plain text.
func (f Filter) Check(j ashby.Job, text string) string {
	title := clean(j.Title)
	if jobtext.StartsWithAnyWordFold(title, f.TitlePrefixes...) == "" {
		return "title doesn't start with an allowed title"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	if len(f.EmploymentTypes) > 0 && !containsFold(f.EmploymentTypes, j.EmploymentType) {
		return fmt.Sprintf("employment type is %q", j.EmploymentType)
	}
	if len(f.WorkplaceTypes) > 0 {
		wt := j.WorkplaceType
		if wt == "" && j.IsRemote {
			wt = "Remote"
		}
		if !containsFold(f.WorkplaceTypes, wt) {
			if wt == "" {
				return "no workplace type listed"
			}
			return "workplace type is " + wt
		}
	}
	if len(f.Places) > 0 && !f.inPlaces(j) {
		return fmt.Sprintf("locations %q aren't in the US", strings.Join(j.Locations(), "; "))
	}
	if f.MaxYearsRequired > 0 {
		if years, sentence, ok := jobtext.YearsRequiredWithSource(text); ok && years > f.MaxYearsRequired {
			if len(sentence) > 160 {
				sentence = sentence[:160] + "…"
			}
			return fmt.Sprintf("asks for %d+ years of experience: %q", years, sentence)
		}
	}
	return ""
}

var (
	// A location that says nothing but "Remote".
	onlyRemote = regexp.MustCompile(`(?i)^\W*remote\W*$`)
	// "non-US", "outside the US" don't mean the US.
	nonUS = regexp.MustCompile(`(?i)\b(non[\s-]*|outside( of)?( the)?\s+)(US|USA|United States)\b`)
)

// inPlaces reports whether a location names one of Places, or the posting is
// just "Remote" with no countries listed. A "Remote" posting that lists
// countries must list the US.
func (f Filter) inPlaces(j ashby.Job) bool {
	for _, l := range j.Locations() {
		if jobtext.ContainsAnyWordFold(nonUS.ReplaceAllString(clean(l), " "), f.Places...) != "" {
			return true
		}
	}
	return len(j.SecondaryLocations) == 0 && onlyRemote.MatchString(clean(j.Location))
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
