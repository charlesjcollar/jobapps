// Package elevenlabs scans ElevenLabs' careers page
// (https://elevenlabs.io/careers/positions), whose postings come from Ashby
// (board "elevenlabs"). A single request returns every posting with its
// description.
//
// ElevenLabs doesn't use levels ("We don't have job titles"), so titles are
// plain: "Full-Stack Engineer (Backend Leaning)". Nearly every posting is
// marked Remote, and its location fields list a sample of countries and
// cities. The description's "Location" section says where the role can
// really be held, and it can be wider than those fields: "This role is
// remote and can be executed globally", "anywhere in the United States",
// "anywhere in Europe and the US East Coast", "any location in Poland".
// Postings don't list pay.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package elevenlabs

import (
	"context"
	"fmt"
	"regexp"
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
	// focus or team may follow, e.g. "Full-Stack Engineer (Backend Leaning) -
	// Platform Engineering".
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
	// mobile app roles are skipped ("Full-Stack Engineer (Front-End
	// Leaning)" too), as is contract work.
	TitleExcludes: []string{
		"Staff", "Principal", "Manager", "Security", "Intern", "in Test", "Quality",
		"Frontend", "Front-End", "Front End",
		"Android", "iOS", "Mobile",
		"Contract", "Contractor", "Freelance",
	},

	// The posting's workplace type must be one of these ("Remote", "Hybrid",
	// "OnSite"), and its employment type one of EmploymentTypes ("FullTime",
	// "PartTime", ...).
	WorkplaceTypes:  []string{"Remote"},
	EmploymentTypes: []string{"FullTime"},

	// The role must be open to the US: one of its location fields names one
	// of Places ("United States", "New York"), or its Location section names
	// one of Countries ("anywhere in the United States", "the US East Coast")
	// or says it's open worldwide ("can be executed globally"). Sentences
	// about offices ("work from our offices in London, New York") don't count.
	Places:    jobtext.USPlaces,
	Countries: []string{"United States", "US", "USA", "U.S."},

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say (most don't).
	MaxYearsRequired: 6,
}

const (
	companyName = "ElevenLabs"
	board       = "elevenlabs"
)

func init() {
	plugins.Register("elevenlabs", New(ashby.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans ElevenLabs postings.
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
		jobs = append(jobs, p.toJob(j, text))
		log.Debug("kept", "title", j.Title, "location", j.Location)
	}
	log.Info("filtered postings", "postings", len(all), "kept", len(jobs))
	return jobs, expireErr
}

func (p *Plugin) toJob(j ashby.Job, text string) store.NewJob {
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(j.Title),
		PostingID:   j.ID,
		Link:        j.JobURL,
	}
	if out.Link == "" {
		out.Link = "https://jobs.ashbyhq.com/elevenlabs/" + j.ID
	}
	if t, ok := j.Published(); ok {
		d := t.UTC()
		out.PostedDate = &d
	}
	// The location fields are a sample of countries; the Location section's
	// first sentence says where the role can be held.
	loc := firstSentence(LocationSection(text))
	if loc == "" {
		loc = strings.Join(j.Locations(), "; ")
	}
	if loc = clean(loc); loc != "" {
		if len(loc) > 200 {
			loc = loc[:200] + "…"
		}
		out.Location = &loc
	}
	salary := j.SalaryRange("USD")
	if salary == "" {
		salary = jobtext.SalaryRange(text)
	}
	if salary != "" {
		out.SalaryRange = &salary
	}
	return out
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// Filter holds the rules in Criteria.
type Filter struct {
	TitlePrefixes    []string
	TitleExcludes    []string
	WorkplaceTypes   []string
	EmploymentTypes  []string
	Places           []string
	Countries        []string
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
	if len(f.WorkplaceTypes) > 0 && !containsFold(f.WorkplaceTypes, j.WorkplaceType) {
		if j.WorkplaceType == "" {
			return "no workplace type listed"
		}
		return "workplace type is " + j.WorkplaceType
	}
	if !f.openToUS(j, text) {
		section := clean(LocationSection(text))
		if section == "" {
			section = "none"
		}
		return fmt.Sprintf("not open to the US: locations %q, Location section %q", strings.Join(j.Locations(), "; "), section)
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

// openToUS applies the location rule in Criteria.
func (f Filter) openToUS(j ashby.Job, text string) bool {
	for _, l := range j.Locations() {
		if jobtext.ContainsAnyWordFold(l, f.Places...) != "" {
			return true
		}
	}
	section := withoutOfficeSentences(LocationSection(text))
	return jobtext.ContainsAnyWordFold(section, f.Countries...) != "" || globalRe.MatchString(section)
}

// globalRe matches wording that opens a role worldwide: "can be executed
// globally", "from anywhere, with ..." (but not "anywhere in Poland").
var globalRe = regexp.MustCompile(`(?i)\b(?:globally|worldwide|anywhere in the world)\b|\banywhere\s*[,.;]|\banywhere\s*$`)

// locationHeading matches the Location section's heading on its own line:
// "LOCATION", "Location", "Location:" (unlike "not your location." in the
// company blurb every posting starts with).
var locationHeading = regexp.MustCompile(`(?m)^[ \t]*(?:LOCATION|Location)[ \t]*:?[ \t]*(?:\n|$)|(?m)^[ \t]*Location:`)

// sectionEnd matches what follows the Location section.
var sectionEnd = regexp.MustCompile(`#LI-|We are an equal opportunity`)

// LocationSection returns the text of the description's Location section, or
// "" if it has none.
func LocationSection(text string) string {
	locs := locationHeading.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return ""
	}
	rest := text[locs[len(locs)-1][1]:]
	if e := sectionEnd.FindStringIndex(rest); e != nil {
		rest = rest[:e[0]]
	}
	if len(rest) > 800 {
		rest = rest[:800]
	}
	return strings.TrimSpace(rest)
}

// sentenceSep splits a section into sentences.
var sentenceSep = regexp.MustCompile(`[.!?](?:\s+|$)|\n+`)

// withoutOfficeSentences drops sentences about offices, which name cities a
// role can be worked from in person, not where it can be held remotely.
func withoutOfficeSentences(section string) string {
	var keep []string
	for _, s := range sentenceSep.Split(section, -1) {
		if !strings.Contains(strings.ToLower(s), "office") {
			keep = append(keep, s)
		}
	}
	return strings.Join(keep, ". ")
}

func firstSentence(section string) string {
	for _, s := range sentenceSep.Split(section, -1) {
		s = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(s), "-•"))
		if s != "" {
			return s + "."
		}
	}
	return ""
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
