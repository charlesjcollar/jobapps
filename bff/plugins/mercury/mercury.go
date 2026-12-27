// Package mercury scans Mercury's careers page
// (https://mercury.com/jobs#job-listings), whose postings come from
// Greenhouse (board "mercury"). A single request returns every posting with
// its description.
//
// Most postings can be held from an office or remotely, and the location
// says so: "San Francisco, CA, New York, NY, Portland, OR, or Remote within
// Canada or United States". Office-only roles just name cities. Pay is in the
// description's Total Rewards section, per region: "US employees (any
// location): $166,600 — $208,300 USD", or one range for the big metros and
// one for elsewhere ("US employees outside of New York City, Los Angeles,
// Seattle, or the San Francisco Bay Area"). The saved salary is the "any
// location" range, or the range outside the metros followed by the metro
// one (see Salary). Postings can carry a
// "Hide on Mercury jobs page?" field; hidden ones are skipped.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package mercury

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
	// team usually follows, e.g. "Senior Software Engineer - Investments".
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

	// The location must offer remote work in one of these countries: "...,
	// or Remote within Canada or United States".
	Countries: []string{"United States", "US", "USA", "U.S."},

	// Drop postings asking for more years of experience than this. A range
	// counts by its lower end ("3-7 years" is 3). Kept when the description
	// doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Mercury"
	board       = "mercury"
	// hideField is the custom field that keeps a posting off mercury.com.
	hideField = "Hide on Mercury jobs page?"
)

func init() {
	plugins.Register("mercury", New(greenhouse.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Mercury postings.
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
		jobs = append(jobs, toJob(j, text))
		log.Debug("kept", "title", j.Title, "location", j.Location.Name)
	}
	log.Info("filtered postings", "postings", len(all), "kept", len(jobs))
	return jobs, expireErr
}

func toJob(j greenhouse.Job, text string) store.NewJob {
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
	if loc := clean(j.Location.Name); loc != "" {
		out.Location = &loc
	}
	if s := Salary(text); s != "" {
		out.SalaryRange = &s
	}
	return out
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// usTier matches a US pay tier's label at the start of a line: "US employees
// (any location):", "US employees in San Francisco:", "US employees outside
// of New York City, ...:".
var usTier = regexp.MustCompile(`(?m)^[ \t]*US employees\b([^\n:]*):`)

// tier is one labeled US pay range.
type tier struct{ label, pay string }

// usTiers returns the description's US pay ranges in order.
func usTiers(text string) []tier {
	var out []tier
	for _, m := range usTier.FindAllStringSubmatchIndex(text, -1) {
		rest := text[m[1]:]
		if next := usTier.FindStringIndex(rest); next != nil {
			rest = rest[:next[0]]
		}
		if len(rest) > 120 {
			rest = rest[:120]
		}
		if pay := jobtext.SalaryRange(rest); pay != "" {
			out = append(out, tier{strings.TrimSpace(text[m[2]:m[3]]), pay})
		}
	}
	return out
}

// Salary returns the US base pay:
//   - the "US employees (any location)" range;
//   - for postings that pay the big metros more, the range outside them
//     with the metro range after it: "$170,400 – $213,000 (in New York
//     City, Los Angeles, Seattle, or the San Francisco Bay Area: $189,400 –
//     $236,700)";
//   - else the first US range, or the first range in the text.
//
// "" if there's none.
func Salary(text string) string {
	tiers := usTiers(text)
	for _, t := range tiers {
		if strings.EqualFold(t.label, "(any location)") {
			return t.pay
		}
	}
	for _, t := range tiers {
		if strings.HasPrefix(strings.ToLower(t.label), "outside") {
			var others []string
			for _, o := range tiers {
				if o != t {
					others = append(others, o.label+": "+o.pay)
				}
			}
			if len(others) == 0 {
				return t.pay
			}
			return t.pay + " (" + strings.Join(others, "; ") + ")"
		}
	}
	if len(tiers) > 0 {
		return tiers[0].pay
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
	if hidden(j) {
		return "hidden on Mercury's jobs page"
	}
	title := clean(j.Title)
	if jobtext.StartsWithAnyWordFold(title, f.TitlePrefixes...) == "" {
		return "title doesn't start with an allowed title"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	if len(f.Countries) > 0 && !f.remoteIn(j.Location.Name) {
		return fmt.Sprintf("not remote in %s: location %q", f.Countries[0], clean(j.Location.Name))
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

func hidden(j greenhouse.Job) bool {
	switch strings.ToLower(j.Field(hideField)) {
	case "true", "yes":
		return true
	}
	return false
}

// remoteRe captures what follows "Remote" in a location: "Remote within
// Canada or United States".
var remoteRe = regexp.MustCompile(`(?i)\bremote\b([^;]*)`)

// remoteIn reports whether the location offers remote work in one of
// Countries.
func (f Filter) remoteIn(location string) bool {
	for _, m := range remoteRe.FindAllStringSubmatch(location, -1) {
		if jobtext.ContainsAnyWordFold(m[1], f.Countries...) != "" {
			return true
		}
	}
	return false
}
