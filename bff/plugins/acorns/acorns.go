// Package acorns scans Acorns' careers page
// (https://www.acorns.com/career-opportunities/), whose postings come from
// Ashby (board "Acorns"). A single request returns every posting with its
// description.
//
// Acorns is remote-first and hires in the US, so nearly every posting's
// location is just "Remote", with no country; that counts as remote in the
// US. Postings that name a place count only when it's in the US. The
// compensation field is empty, so pay comes from the description's closing
// line: "The pay range for this position ... is expected to be between
// $188,200 and $221,400/year" (or "$188,200-$221,400/year").
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package acorns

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
	// team or focus may follow, e.g. "Senior Full-Stack Software Engineer,
	// Community Building".
	TitlePrefixes: []string{
		"Software Engineer",
		"Senior Software Engineer",
		"Sr. Software Engineer",
		"Software Developer",
		"Senior Software Developer",
		"Backend Software Engineer",
		"Senior Backend Software Engineer",
		"Sr. Backend Software Engineer",
		"Back-End Software Engineer",
		"Senior Back-End Software Engineer",
		"Backend Engineer",
		"Senior Backend Engineer",
		"Sr. Backend Engineer",
		"Back-End Engineer",
		"Senior Back-End Engineer",
		"Full Stack Engineer",
		"Senior Full Stack Engineer",
		"Sr. Full Stack Engineer",
		"Full-Stack Engineer",
		"Senior Full-Stack Engineer",
		"Sr. Full-Stack Engineer",
		"Full Stack Software Engineer",
		"Senior Full Stack Software Engineer",
		"Sr. Full Stack Software Engineer",
		"Full-Stack Software Engineer",
		"Senior Full-Stack Software Engineer",
		"Sr. Full-Stack Software Engineer",
		"Fullstack Engineer",
		"Senior Fullstack Engineer",
		"Fullstack Software Engineer",
		"Senior Fullstack Software Engineer",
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
		"Contract", "Contractor", "Freelance", "Part-time",
	},

	// The posting must be remote in the US: a location that's just "Remote",
	// or one that says Remote (or a Remote posting's location) and names one
	// of Places. Its employment type must be one of EmploymentTypes
	// ("FullTime", "PartTime", "Contract", ...).
	EmploymentTypes: []string{"FullTime"},
	Places:          jobtext.USPlaces,

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Acorns"
	board       = "Acorns"
)

func init() {
	plugins.Register("acorns", New(ashby.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Acorns postings.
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
	if loc := clean(strings.Join(j.Locations(), "; ")); loc != "" {
		out.Location = &loc
	}
	salary := j.SalaryRange("USD")
	if salary == "" {
		salary = payRange(text)
	}
	if salary == "" {
		salary = jobtext.SalaryRange(text)
	}
	if salary != "" {
		out.SalaryRange = &salary
	}
	return out
}

// payRe matches the description's pay line: "The pay range for this position
// ... is expected to be between $188,200 and $221,400/year", also with a dash
// instead of "and" or without dollar signs ("between 94,000-111,500/year").
var payRe = regexp.MustCompile(`(?i)pay range\b[^.]*?\bbetween\s+\$?\s?(\d[\d,]*)\s*(?:and|to|-|–|—)\s*\$?\s?(\d[\d,]*)\s*(/\s*hour|per hour)?`)

// payRange returns the yearly salary from the pay line, e.g. "$188,200 –
// $221,400", or "" if there isn't one or it's hourly.
func payRange(text string) string {
	m := payRe.FindStringSubmatch(text)
	if m == nil || m[3] != "" {
		return ""
	}
	lo, errLo := strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
	hi, errHi := strconv.Atoi(strings.ReplaceAll(m[2], ",", ""))
	if errLo != nil || errHi != nil || lo < 1000 || hi < lo {
		return ""
	}
	return jobtext.DollarRange(lo, hi)
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// Filter holds the rules in Criteria.
type Filter struct {
	TitlePrefixes    []string
	TitleExcludes    []string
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
	if len(f.Places) > 0 && !f.remoteInPlaces(j) {
		wt := j.WorkplaceType
		if wt == "" {
			wt = "no workplace type"
		}
		return fmt.Sprintf("not remote in the US: %s, locations %q", wt, strings.Join(j.Locations(), "; "))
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

// remoteRe matches the word Remote in a location: "Remote (US)".
var remoteRe = regexp.MustCompile(`(?i)\bremote\b`)

// onlyRemote matches a location that says nothing but "Remote".
var onlyRemote = regexp.MustCompile(`(?i)^\W*remote\W*$`)

// nonUS matches "non-US", "outside the US", which don't mean the US.
var nonUS = regexp.MustCompile(`(?i)\b(non[\s-]*|outside( of)?( the)?\s+)(US|USA|United States)\b`)

// remoteInPlaces reports whether the posting is open to remote work in one
// of Places: a location that's just "Remote" (Acorns hires in the US), one
// like "Remote (US)", or a Remote posting with a location in Places or a US
// city ("Irvine, CA").
func (f Filter) remoteInPlaces(j ashby.Job) bool {
	remote := strings.EqualFold(j.WorkplaceType, "Remote")
	for _, l := range j.Locations() {
		l = clean(l)
		if onlyRemote.MatchString(l) {
			return true
		}
		inPlaces := jobtext.ContainsAnyWordFold(nonUS.ReplaceAllString(l, " "), f.Places...) != "" ||
			jobtext.NamesUSStateCode(l)
		if inPlaces && (remote || remoteRe.MatchString(l)) {
			return true
		}
	}
	return false
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
