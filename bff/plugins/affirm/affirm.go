// Package affirm scans Affirm's careers page
// (https://www.affirm.com/careers#jobOpenings), whose postings come from
// Greenhouse (board "affirm"). A single request returns every posting with
// its description.
//
// Affirm is remote-first and posts each role once per country: the location
// field says "Remote US", "Remote Canada", "Remote Poland" and so on, while
// the offices list every country the role is open in. So only the location
// field counts.
//
// Postings give two US base pay ranges, one for CA, WA, NY, NJ and CT and one
// for all other states; both are saved.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package affirm

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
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
	// specialty may follow, e.g. "Senior Software Engineer, Backend (Batch
	// Infra)". "Software Engineer" also covers "Software Engineer II".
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
	// whole words: "Intern" doesn't match "Internal", and "Software Engineer
	// I" doesn't match "Software Engineer II"). Entry-level roles are
	// skipped; Software Engineer II and Senior are kept. Frontend-only and
	// mobile app roles are skipped, as is contract work.
	TitleExcludes: []string{
		"Staff", "Principal", "Manager", "Security", "Intern", "in Test", "Quality",
		"Software Engineer I", "Early Career",
		"Frontend", "Front-End", "Front End",
		"Android", "iOS", "Mobile",
		"Contract", "Contractor",
	},

	// The location (choices separated by ";") must include one of these.
	Locations: []string{"Remote US"},

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Affirm"
	board       = "affirm"
)

func init() {
	plugins.Register("affirm", New(greenhouse.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Affirm postings.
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
		out.Link = "https://job-boards.greenhouse.io/affirm/jobs/" + j.PostingID()
	}
	if t, ok := j.Published(); ok {
		d := t.UTC()
		out.PostedDate = &d
	}
	if loc := clean(j.Location.Name); loc != "" {
		out.Location = &loc
	}
	salary := PayRanges(text)
	if salary == "" {
		salary = jobtext.SalaryRange(text)
	}
	if salary != "" {
		out.SalaryRange = &salary
	}
	return out
}

// payRe matches Affirm's pay lines: "USA base pay range (CA, WA, NY, NJ, CT)
// per year: $ 195,000 - 255,000" (the second "$" is sometimes left out).
var payRe = regexp.MustCompile(`(?i)base pay range\s*\(([^)]*)\)[^$]{0,40}\$\s*(\d[\d,]*)\s*(?:-|–|—|to)\s*\$?\s*(\d[\d,]*)`)

// PayRanges returns the posting's US base pay ranges, the "all other U.S.
// states" one first: "$173,000 – $233,000 (CA, WA, NY, NJ, CT: $195,000 –
// $255,000)". It returns "" when the text has none. Ranges that look mistyped
// ("$204,00 - $264,000") are skipped.
func PayRanges(text string) string {
	var main string
	var others []string
	for _, m := range payRe.FindAllStringSubmatch(text, -1) {
		lo, okLo := dollars(m[2])
		hi, okHi := dollars(m[3])
		if !okLo || !okHi || lo < 1000 || hi < lo || lo*2 < hi {
			continue
		}
		r := jobtext.DollarRange(lo, hi)
		label := clean(m[1])
		if main == "" && strings.Contains(strings.ToLower(label), "all other") {
			main = r
			continue
		}
		others = append(others, label+": "+r)
	}
	switch {
	case main == "" && len(others) == 0:
		return ""
	case main == "":
		return strings.Join(others, "; ")
	case len(others) == 0:
		return main
	}
	return main + " (" + strings.Join(others, "; ") + ")"
}

func dollars(s string) (int, bool) {
	n, err := strconv.Atoi(strings.ReplaceAll(s, ",", ""))
	return n, err == nil
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// Filter holds the rules in Criteria.
type Filter struct {
	TitlePrefixes    []string
	TitleExcludes    []string
	Locations        []string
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
	if len(f.Locations) > 0 && !f.inLocations(j.Location.Name) {
		return fmt.Sprintf("location isn't %s: %q", strings.Join(f.Locations, " or "), clean(j.Location.Name))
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

// inLocations reports whether one of the location's ";"-separated choices is
// one of Locations.
func (f Filter) inLocations(location string) bool {
	for _, c := range strings.Split(location, ";") {
		c = clean(c)
		for _, l := range f.Locations {
			if strings.EqualFold(c, l) {
				return true
			}
		}
	}
	return false
}
