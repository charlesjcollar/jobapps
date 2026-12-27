// Package murmuration scans Murmuration's job board
// (https://apply.workable.com/murmuration), hosted on Workable. A single
// request returns every posting with its description.
//
// Murmuration hires remotely across the US: postings are marked remote, list
// "United States", and say "open to candidates anywhere in the United
// States". Instead of a pay range, the "Location and Compensation" section
// gives one starting salary ("The starting salary for this position is
// $190,576"), sometimes one per level ("$196,105 at the M3 level and $228,497
// at the M4 level"). The saved salary is that figure, or the span of the
// levels, marked "starting". Requirements sometimes state years without the
// word "experience" ("10+ years in software engineering"); lines that start
// with a number of years count too.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package murmuration

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"jobapps/bff/plugins"
	"jobapps/bff/plugins/shared/jobtext"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/plugins/shared/workable"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

// Criteria decides which postings are kept. All checks must pass.
var Criteria = Filter{
	// Title must start with one of these (case-insensitive, whole words). A
	// team or focus may follow, e.g. "Senior Software Engineer, Example Team".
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
		"Contract", "Contractor", "Freelance",
	},

	// The posting must be marked remote, and one of its locations must be in
	// one of these countries (Workable's two-letter country codes).
	RemoteOnly:   true,
	CountryCodes: []string{"US"},

	// The posting's employment type must be one of these ("Full-time",
	// "Part-time", "Contract", ...). Kept when the posting doesn't say.
	EmploymentTypes: []string{"Full-time"},

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Murmuration"
	account     = "murmuration"
)

func init() {
	plugins.Register("murmuration", New(workable.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Murmuration postings.
type Plugin struct {
	client *workable.Client
	filter Filter
}

func New(base string, w *web.Client, f Filter) *Plugin {
	return &Plugin{client: &workable.Client{BaseURL: base, Account: account, Web: w}, filter: f}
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
		openIDs[i] = j.Shortcode
	}
	_, expireErr := scan.ExpireMissing(ctx, companyName, openIDs)

	var jobs []store.NewJob
	for _, j := range all {
		text := j.Text()
		if reason := p.filter.Check(j, text); reason != "" {
			log.Debug("rejected", "title", j.Title, "location", locations(j), "reason", reason)
			continue
		}
		if strings.TrimSpace(text) == "" {
			log.Warn("posting has an empty description; can't check years of experience", "title", j.Title)
		}
		jobs = append(jobs, toJob(j, text))
		log.Debug("kept", "title", j.Title, "location", locations(j))
	}
	log.Info("filtered postings", "postings", len(all), "kept", len(jobs))
	return jobs, expireErr
}

func toJob(j workable.Job, text string) store.NewJob {
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(j.Title),
		PostingID:   j.Shortcode,
		Link:        "https://apply.workable.com/" + account + "/j/" + j.Shortcode,
	}
	if t, ok := j.Published(); ok {
		out.PostedDate = &t
	}
	// "Remote, United States".
	loc := locations(j)
	if j.Telecommuting {
		if loc == "" {
			loc = "Remote"
		} else {
			loc = "Remote, " + loc
		}
	}
	if loc != "" {
		out.Location = &loc
	}
	if s := Salary(text); s != "" {
		out.SalaryRange = &s
	}
	return out
}

func locations(j workable.Job) string {
	var out []string
	for _, l := range j.Places() {
		if s := clean(l.String()); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "; ")
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// Filter holds the rules in Criteria.
type Filter struct {
	TitlePrefixes    []string
	TitleExcludes    []string
	RemoteOnly       bool
	CountryCodes     []string
	EmploymentTypes  []string
	MaxYearsRequired int
}

// Check returns why the posting was rejected, or "" to keep it. text is the
// description as plain text.
func (f Filter) Check(j workable.Job, text string) string {
	title := clean(j.Title)
	if jobtext.StartsWithAnyWordFold(title, f.TitlePrefixes...) == "" {
		return "title doesn't start with an allowed title"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	if f.RemoteOnly && !j.Telecommuting {
		return "not marked remote"
	}
	if len(f.CountryCodes) > 0 && !f.inCountries(j) {
		return fmt.Sprintf("locations %q aren't in %s", locations(j), strings.Join(f.CountryCodes, ", "))
	}
	if et := strings.TrimSpace(j.EmploymentType); et != "" && len(f.EmploymentTypes) > 0 && !containsFold(f.EmploymentTypes, et) {
		return fmt.Sprintf("employment type is %q", et)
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

func (f Filter) inCountries(j workable.Job) bool {
	for _, l := range j.Places() {
		code := l.CountryCode
		if code == "" && strings.EqualFold(l.Country, "United States") {
			code = "US"
		}
		if containsFold(f.CountryCodes, code) {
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

// compensationRe finds the pay section: from "salary"/"salaries" to the
// sentence after it ("We set compensation using market data ...").
var compensationRe = regexp.MustCompile(`(?is)\bsalar(?:y|ies)\b(.{0,400}?)(?:We set compensation|Our Culture|$)`)

// amountRe matches a dollar amount: "$190,576", "$225,324".
var amountRe = regexp.MustCompile(`\$\s*(\d{1,3}(?:,\d{3})+|\d{4,})`)

// Salary returns the posting's pay: a range if the description gives one
// ("$150,000 – $180,000"), else its starting salary ("$190,576 starting"), or
// the span of its per-level starting salaries ("$196,105 – $228,497
// starting"). "" if it lists none.
func Salary(text string) string {
	if s := jobtext.SalaryRange(text); s != "" {
		return s
	}
	m := compensationRe.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	lo, hi := 0, 0
	for _, a := range amountRe.FindAllStringSubmatch(m[1], -1) {
		n, err := strconv.Atoi(strings.ReplaceAll(a[1], ",", ""))
		if err != nil || n < 10000 {
			continue // not a yearly salary
		}
		if lo == 0 || n < lo {
			lo = n
		}
		if n > hi {
			hi = n
		}
	}
	switch {
	case lo == 0:
		return ""
	case lo == hi:
		return dollars(lo) + " starting"
	default:
		return jobtext.DollarRange(lo, hi) + " starting"
	}
}

// dollars formats n as "$190,576".
func dollars(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return "$" + s
}
