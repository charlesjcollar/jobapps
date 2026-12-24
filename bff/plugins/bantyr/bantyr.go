// Package bantyr scans Bantyr's careers page (https://bantyr.io/careers).
// The page is an app that reads Bantyr's own API: one request lists every
// open role (id and title only), and one request per role returns its
// description and qualifications. Postings have no posted date.
//
// Bantyr titles put the focus first ("Payment Processing Software Engineer",
// "Founding Senior Backend Engineer", "API Engineer"), so the title only has
// to contain one of the roles below. Most descriptions end in a terms line,
// "Remote · Full-time or part-time · $150,000–$200,000 per year for
// full-time (part-time is pro-rated)"; some leave it out and say nothing
// about where the role is held. Those are kept. Qualifications state years
// without the word "experience" ("4+ years building backend systems in
// production"), so years are read from each qualification.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package bantyr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"jobapps/bff/plugins"
	"jobapps/bff/plugins/shared/jobtext"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

// Criteria decides which postings are kept. All checks must pass.
var Criteria = Filter{
	// Title must contain one of these (case-insensitive, whole words), e.g.
	// "Payment Processing Software Engineer".
	TitleRoles: []string{
		"Software Engineer",
		"Software Developer",
		"Backend Engineer",
		"Back-End Engineer",
		"Back End Engineer",
		"Full Stack Engineer",
		"Full-Stack Engineer",
		"API Engineer",
		"Product Engineer",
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

	// When a posting has a terms line, it must start with one of
	// WorkplaceTypes ("Remote", "Hybrid", "On-site") and offer one of
	// EmploymentTypes ("Full-time or part-time" offers both). A posting
	// without a terms line is kept.
	WorkplaceTypes:  []string{"Remote"},
	EmploymentTypes: []string{"Full-time", "Full time"},

	// Drop postings asking for more years of experience than this (the
	// largest a qualification asks for, "Nice to have" ones aside). Kept when
	// none say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Bantyr"
	// DefaultAPIURL is the origin of the API behind the careers page.
	DefaultAPIURL = "https://api.bantyr.io"
	siteURL       = "https://bantyr.io"
)

func init() {
	plugins.Register("bantyr", New(DefaultAPIURL, web.New(), Criteria))
}

// Plugin scans Bantyr postings.
type Plugin struct {
	api    string
	web    *web.Client
	filter Filter
}

func New(api string, w *web.Client, f Filter) *Plugin {
	return &Plugin{api: strings.TrimRight(api, "/"), web: w, filter: f}
}

func (p *Plugin) Name() string { return companyName }

// Listing is one role in the list.
type Listing struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// Posting is one role's details.
type Posting struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Details        string   `json:"details"`
	Qualifications []string `json:"qualifications"`
}

func (p *Plugin) Scan(ctx context.Context) ([]store.NewJob, error) {
	log := scan.Logger(ctx)

	listURL := p.api + "/api/careers/jobs"
	var list struct {
		Jobs *[]Listing `json:"jobs"`
	}
	if err := p.web.GetJSON(ctx, listURL, &list); err != nil {
		return nil, fmt.Errorf("bantyr job list: %w", err)
	}
	if list.Jobs == nil {
		return nil, fmt.Errorf("bantyr job list %s: response has no \"jobs\" field; the API may have changed", listURL)
	}
	all := *list.Jobs

	// Saved postings missing from the full (unfiltered) list have come down.
	openIDs := make([]string, 0, len(all))
	for _, l := range all {
		if l.ID != "" {
			openIDs = append(openIDs, l.ID)
		}
	}
	_, expireErr := scan.ExpireMissing(ctx, companyName, openIDs)

	// First pass on titles: no extra requests needed.
	var candidates []Listing
	for _, l := range all {
		if l.ID == "" {
			log.Warn("role has no id; skipping it", "title", l.Title)
			continue
		}
		if reason := p.filter.CheckTitle(l.Title); reason != "" {
			log.Debug("rejected", "title", l.Title, "reason", reason)
			continue
		}
		candidates = append(candidates, l)
	}
	log.Info("filtered titles", "postings", len(all), "candidates", len(candidates))

	// Second pass needs each candidate's details.
	var jobs []store.NewJob
	var detailErrs []error
	for _, l := range candidates {
		if ctx.Err() != nil {
			detailErrs = append(detailErrs, ctx.Err())
			break
		}
		var d Posting
		err := p.web.GetJSON(ctx, p.api+"/api/careers/jobs/"+url.PathEscape(l.ID), &d)
		var he *web.HTTPError
		if errors.As(err, &he) && he.Status == http.StatusNotFound {
			// Taken down since the list was fetched; the next scan expires it.
			log.Debug("rejected", "title", l.Title, "reason", "role no longer found")
			continue
		}
		if err != nil {
			log.Warn("couldn't fetch posting details; skipping it this scan", "title", l.Title, "err", err)
			detailErrs = append(detailErrs, fmt.Errorf("bantyr posting %q: %w", l.Title, err))
			continue
		}
		if d.Title == "" {
			d.Title = l.Title
		}
		if strings.TrimSpace(d.Details) == "" && len(d.Qualifications) == 0 {
			log.Warn("posting has an empty description; can't check years of experience", "title", l.Title)
		}
		if reason := p.filter.CheckDetails(d); reason != "" {
			log.Debug("rejected", "title", l.Title, "reason", reason)
			continue
		}
		jobs = append(jobs, toJob(l.ID, d))
		log.Debug("kept", "title", l.Title)
	}
	log.Info("filtered postings", "postings", len(all), "kept", len(jobs))

	err := expireErr
	if len(detailErrs) > 0 {
		err = errors.Join(err, fmt.Errorf("%d of %d postings couldn't be checked: %w", len(detailErrs), len(candidates), detailErrs[0]))
	}
	return jobs, err
}

func toJob(id string, d Posting) store.NewJob {
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(d.Title),
		PostingID:   id,
		Link:        siteURL + "/careers/" + url.PathEscape(id),
	}
	if t, ok := Terms(d.Details); ok {
		if w := clean(t.Workplace); w != "" {
			out.Location = &w
		}
	}
	if s := jobtext.SalaryRange(d.Details); s != "" {
		out.SalaryRange = &s
	}
	return out
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// Filter holds the rules in Criteria.
type Filter struct {
	TitleRoles       []string
	TitleExcludes    []string
	WorkplaceTypes   []string
	EmploymentTypes  []string
	MaxYearsRequired int
}

// CheckTitle returns why a title was rejected, or "" if its details should
// be checked.
func (f Filter) CheckTitle(title string) string {
	title = clean(title)
	if jobtext.ContainsAnyWordFold(title, f.TitleRoles...) == "" {
		return "title doesn't name an allowed role"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	return ""
}

// CheckDetails returns why a posting was rejected, or "" to keep it.
func (f Filter) CheckDetails(d Posting) string {
	if reason := f.CheckTitle(d.Title); reason != "" {
		return reason
	}
	if t, ok := Terms(d.Details); ok {
		if len(f.WorkplaceTypes) > 0 && jobtext.StartsWithAnyWordFold(clean(t.Workplace), f.WorkplaceTypes...) == "" {
			return fmt.Sprintf("workplace is %q", clean(t.Workplace))
		}
		if len(f.EmploymentTypes) > 0 && jobtext.ContainsAnyWordFold(t.Line, f.EmploymentTypes...) == "" {
			return fmt.Sprintf("not full time: %q", clean(t.Line))
		}
	}
	if f.MaxYearsRequired > 0 {
		if years, q, ok := YearsRequired(d); ok && years > f.MaxYearsRequired {
			if len(q) > 160 {
				q = q[:160] + "…"
			}
			return fmt.Sprintf("asks for %d+ years of experience: %q", years, q)
		}
	}
	return ""
}

// TermsLine is a description's terms line, e.g. "Remote · Full-time or
// part-time · $150,000–$200,000 per year".
type TermsLine struct {
	Line      string
	Workplace string // the first part, e.g. "Remote"
}

// Terms returns the description's terms line: the last line with "·"
// separators that names a workplace or employment type.
func Terms(details string) (TermsLine, bool) {
	lines := strings.Split(details, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if !strings.Contains(l, "·") || !termsWords.MatchString(l) {
			continue
		}
		return TermsLine{Line: l, Workplace: strings.TrimSpace(strings.SplitN(l, "·", 2)[0])}, true
	}
	return TermsLine{}, false
}

var termsWords = regexp.MustCompile(`(?i)\b(?:remote|hybrid|on-?site|in-person|full[- ]time|part[- ]time)\b`)

// yearsRe matches "4+ years", "3-5 years", "6 years"; a range counts by its
// lower end.
var yearsRe = regexp.MustCompile(`(?i)\b(\d{1,2})\s*\+?\s*(?:(?:-|–|to)\s*\d{1,2}\s*\+?\s*)?years?\b`)

// YearsRequired returns the most years any qualification asks for, counting
// each by its first number ("4+ years building backend systems, including
// 2+ years on payments" asks for 4), and skipping "Nice to have" ones. It
// falls back to the description's own wording.
func YearsRequired(d Posting) (years int, source string, ok bool) {
	for _, q := range d.Qualifications {
		q = clean(q)
		if strings.HasPrefix(strings.ToLower(q), "nice to have") {
			continue
		}
		m := yearsRe.FindStringSubmatch(q)
		if m == nil {
			continue
		}
		if n, err := strconv.Atoi(m[1]); err == nil && n > years {
			years, source, ok = n, q, true
		}
	}
	if ok {
		return years, source, ok
	}
	return jobtext.YearsRequiredWithSource(d.Details)
}
