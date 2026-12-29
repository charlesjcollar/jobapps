// Package zillow scans Zillow's careers site
// (https://zillow.wd5.myworkdayjobs.com/Zillow_Group_External), hosted on
// Workday. The search lists every posting (20 per page) with its title and
// location; postings whose title and location pass are then fetched one by
// one for their description. Workday rate-limits bursts, so requests are 3
// seconds apart and a scan takes a minute or two.
//
// Zillow's engineering titles are "Software Development Engineer" and
// "Senior Software Development Engineer", with a team after a comma. Remote
// US roles have the location "Remote-USA" (or a state, "Remote-CA") and the
// workplace type Remote. Years
// are stated plainly ("8+ years of professional software engineering
// experience"). Pay is listed per group of states ("In California, ... the
// standard base pay range for this role is $164,400.00 - $262,600.00
// annually"); the saved salary spans all of them, marked "by state".
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package zillow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"jobapps/bff/plugins"
	"jobapps/bff/plugins/shared/jobtext"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/plugins/shared/workday"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

// Criteria decides which postings are kept. All checks must pass.
var Criteria = Filter{
	// Title must start with one of these (case-insensitive, whole words). A
	// team usually follows, e.g. "Senior Software Development Engineer, Big
	// Data".
	TitlePrefixes: []string{
		"Software Development Engineer",
		"Senior Software Development Engineer",
		"Software Engineer",
		"Senior Software Engineer",
		// "Software Engineering, Full Stack".
		"Software Engineering",
		"Senior Software Engineering",
		"Backend Engineer",
		"Senior Backend Engineer",
		"Full Stack Engineer",
		"Senior Full Stack Engineer",
		"Full-Stack Engineer",
		"Senior Full-Stack Engineer",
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

	// The posting must be remote in the US: its location is "Remote-USA" or
	// a US state ("Remote-CA"), or it lists several locations and its
	// workplace type is one of RemoteTypes. Its country must be one of
	// Countries.
	RemoteTypes: []string{"Remote"},
	Countries:   []string{"United States of America", "United States"},
	// The posting's time type must be one of these ("Full time", "Part
	// time").
	TimeTypes: []string{"Full time"},

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const companyName = "Zillow"

func init() {
	// Workday answers 429 after a burst of requests a second or so apart.
	w := web.New()
	w.MinInterval = 3 * time.Second
	plugins.Register("zillow", New("https://zillow.wd5.myworkdayjobs.com", w, Criteria))
}

// Timeout allows for the slow pacing the site needs: about 11 search pages
// plus one request per candidate, 3 seconds apart.
func (p *Plugin) Timeout() time.Duration { return 10 * time.Minute }

// Plugin scans Zillow postings.
type Plugin struct {
	client *workday.Client
	filter Filter
}

func New(base string, w *web.Client, f Filter) *Plugin {
	return &Plugin{client: &workday.Client{BaseURL: base, Tenant: "zillow", Site: "Zillow_Group_External", Web: w}, filter: f}
}

func (p *Plugin) Name() string { return companyName }

func (p *Plugin) Scan(ctx context.Context) ([]store.NewJob, error) {
	log := scan.Logger(ctx)

	all, err := p.client.Jobs(ctx)
	if err != nil {
		return nil, err
	}

	// Saved postings missing from the full (unfiltered) list have come down.
	// A requisition posted in several locations is listed once per location.
	var openIDs []string
	seen := map[string]bool{}
	for _, s := range all {
		if id := s.ReqID(); id != "" && !seen[id] {
			seen[id] = true
			openIDs = append(openIDs, id)
		}
	}
	_, expireErr := scan.ExpireMissing(ctx, companyName, openIDs)

	// First pass on titles: no extra requests needed.
	var candidates []workday.Summary
	picked := map[string]bool{}
	for _, s := range all {
		id := s.ReqID()
		if id == "" {
			log.Warn("posting has no requisition id; skipping it", "title", s.Title, "path", s.ExternalPath)
			continue
		}
		if reason := p.filter.CheckTitle(s.Title); reason != "" {
			log.Debug("rejected", "title", s.Title, "location", s.LocationsText, "reason", reason)
			continue
		}
		if reason := p.filter.CheckListedLocation(s.LocationsText); reason != "" {
			log.Debug("rejected", "title", s.Title, "location", s.LocationsText, "reason", reason)
			continue
		}
		if picked[id] {
			continue // the same requisition in another location
		}
		picked[id] = true
		candidates = append(candidates, s)
	}
	log.Info("filtered titles", "postings", len(all), "candidates", len(candidates))

	// Second pass needs each candidate's details.
	var jobs []store.NewJob
	var detailErrs []error
	for _, s := range candidates {
		if ctx.Err() != nil {
			detailErrs = append(detailErrs, ctx.Err())
			break
		}
		d, err := p.client.Posting(ctx, s.ExternalPath)
		var he *web.HTTPError
		if errors.As(err, &he) && he.Status == http.StatusNotFound {
			// Taken down since the search; the next scan expires it.
			log.Debug("rejected", "title", s.Title, "reason", "posting no longer found")
			continue
		}
		if err != nil {
			log.Warn("couldn't fetch posting details; skipping it this scan", "title", s.Title, "err", err)
			detailErrs = append(detailErrs, err)
			continue
		}
		text := d.Text()
		if strings.TrimSpace(text) == "" {
			log.Warn("posting has an empty description; can't check years of experience", "title", s.Title)
		}
		if reason := p.filter.CheckDetails(d, text); reason != "" {
			log.Debug("rejected", "title", s.Title, "location", d.Location, "reason", reason)
			continue
		}
		jobs = append(jobs, p.toJob(s, d, text))
		log.Debug("kept", "title", s.Title, "location", d.Location)
	}
	log.Info("filtered postings", "postings", len(all), "kept", len(jobs))

	err = expireErr
	if len(detailErrs) > 0 {
		err = errors.Join(err, fmt.Errorf("%d of %d postings couldn't be checked: %w", len(detailErrs), len(candidates), detailErrs[0]))
	}
	return jobs, err
}

func (p *Plugin) toJob(s workday.Summary, d workday.Posting, text string) store.NewJob {
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(s.Title),
		PostingID:   s.ReqID(),
		Link:        d.ExternalURL,
	}
	if d.Title != "" {
		out.JobTitle = clean(d.Title)
	}
	if out.Link == "" {
		out.Link = p.client.SiteURL(s.ExternalPath)
	}
	if t, ok := d.Published(); ok {
		out.PostedDate = &t
	}
	if loc := clean(strings.Join(d.Locations(), "; ")); loc != "" {
		out.Location = &loc
	}
	if pay := Salary(text); pay != "" {
		out.SalaryRange = &pay
	}
	return out
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// payRe matches one pay range: "$164,400.00 - $262,600.00".
var payRe = regexp.MustCompile(`\$\s*(\d[\d,]*)(?:\.\d+)?\s*(?:-|–|—|to)\s*\$\s*(\d[\d,]*)(?:\.\d+)?`)

// Salary returns the base pay across every range listed: "$164,400 –
// $262,600" for one, or "$156,200 – $262,600 (by state)" when the posting
// lists one per group of states. "" if it lists none.
func Salary(text string) string {
	lo, hi, n := 0, 0, 0
	for _, m := range payRe.FindAllStringSubmatch(text, -1) {
		a, errA := strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
		b, errB := strconv.Atoi(strings.ReplaceAll(m[2], ",", ""))
		if errA != nil || errB != nil || a < 10000 || b < a {
			continue // not a yearly salary range
		}
		if n == 0 || a < lo {
			lo = a
		}
		if b > hi {
			hi = b
		}
		n++
	}
	switch n {
	case 0:
		return ""
	case 1:
		return jobtext.DollarRange(lo, hi)
	default:
		return jobtext.DollarRange(lo, hi) + " (by state)"
	}
}

// Filter holds the rules in Criteria.
type Filter struct {
	TitlePrefixes    []string
	TitleExcludes    []string
	RemoteTypes      []string
	Countries        []string
	TimeTypes        []string
	MaxYearsRequired int
}

// CheckTitle returns why a title was rejected, or "" if its details should
// be checked.
func (f Filter) CheckTitle(title string) string {
	title = clean(title)
	if jobtext.StartsWithAnyWordFold(title, f.TitlePrefixes...) == "" {
		return "title doesn't start with an allowed title"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	return ""
}

// CheckDetails returns why a posting was rejected, or "" to keep it. text is
// the description as plain text.
func (f Filter) CheckDetails(d workday.Posting, text string) string {
	if d.Title != "" {
		if reason := f.CheckTitle(d.Title); reason != "" {
			return reason
		}
	}
	if !f.remote(d) {
		rt := d.RemoteType
		if rt == "" {
			rt = "none"
		}
		return fmt.Sprintf("not remote: workplace type %s, location %q", rt, d.Location)
	}
	if len(f.Countries) > 0 && !containsFold(f.Countries, d.Country.Descriptor) {
		return fmt.Sprintf("country is %q", d.Country.Descriptor)
	}
	if len(f.TimeTypes) > 0 && !containsFold(f.TimeTypes, d.TimeType) {
		return fmt.Sprintf("time type is %q", d.TimeType)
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

func (f Filter) remote(d workday.Posting) bool {
	if d.RemoteType != "" {
		return containsFold(f.RemoteTypes, d.RemoteType)
	}
	for _, l := range d.Locations() {
		if RemoteUSLocation(l) {
			return true
		}
	}
	return false
}

// RemoteUSLocation reports whether a Workday location is remote in the US:
// "Remote-USA", or a state, "Remote-CA" ("Remote-Germany" isn't).
func RemoteUSLocation(location string) bool {
	rest, ok := strings.CutPrefix(strings.TrimSpace(location), "Remote-")
	return ok && (strings.EqualFold(rest, "USA") || jobtext.IsUSStateCode(rest))
}

// multipleLocations matches search results' "2 Locations".
var multipleLocations = regexp.MustCompile(`(?i)^\s*\d+\s+Locations\s*$`)

// CheckListedLocation returns why a search result's location rules it out,
// or "" if its details should be checked: it's remote in the US, or lists
// several locations (only the details say which).
func (f Filter) CheckListedLocation(locationsText string) string {
	if RemoteUSLocation(locationsText) || multipleLocations.MatchString(locationsText) {
		return ""
	}
	return fmt.Sprintf("not remote in the US: location %q", clean(locationsText))
}

func containsFold(list []string, s string) bool {
	s = strings.TrimSpace(s)
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
