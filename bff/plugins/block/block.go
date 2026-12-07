// Package block scans Block's careers page (https://block.xyz/careers/jobs),
// whose postings come from Greenhouse (board "block"). The board covers all of
// Block's brands (Block, Cash App, Square, Afterpay), and each posting is saved
// under its brand's name, e.g. "Cash App". A single request returns every
// posting with its description and custom fields.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package block

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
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
	// The posting's "Career Site Function" must be one of these; it's the
	// "Teams" filter on Block's careers page.
	Functions: []string{"Software Engineering"},

	// Title must start with one of these (case-insensitive, whole words). A
	// team usually follows, e.g. "Senior Software Engineer, Developer Platform".
	TitlePrefixes: []string{
		"Software Engineer",
		"Senior Software Engineer",
		"Software Developer",
		"Senior Software Developer",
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

	// Keep only postings marked "Position open to remote".
	RemoteOnly: true,
	// The posting's location must name one of these (whole words). Block lists
	// a remote role under its hub, e.g. "Bay Area, CA, United States of America".
	Countries: []string{"United States", "USA", "US"},

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	board = "block"
	// defaultBrand names postings with no brand.
	defaultBrand = "Block"

	functionField = "Career Site Function"
	brandField    = "Brands"
	remoteField   = "Position open to remote"
)

// knownBrands are the company names this plugin saves jobs under. Each one is
// checked for expired postings on every scan, even when it has no postings
// listed right now. Brands seen on the board are checked too.
var knownBrands = []string{"Block", "Cash App", "Square", "Afterpay", "TIDAL", "Bitkey", "Proto"}

// salaryFields are Block's US pay zones, highest-paid first. A posting's
// salary is shown as the lowest zone's minimum to the highest zone's maximum.
var salaryFields = []string{"Zone A Salary Range", "Zone B Salary Range", "Zone C Salary Range", "Zone D Salary Range"}

func init() {
	plugins.Register("block", New(greenhouse.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Block postings.
type Plugin struct {
	client *greenhouse.Client
	filter Filter
}

func New(base string, w *web.Client, f Filter) *Plugin {
	return &Plugin{client: &greenhouse.Client{BaseURL: base, Board: board, Web: w}, filter: f}
}

// Name is what the scan shows; jobs are saved under their brand (see Brand).
func (p *Plugin) Name() string { return "Block" }

func (p *Plugin) Scan(ctx context.Context) ([]store.NewJob, error) {
	log := scan.Logger(ctx)

	all, err := p.client.Jobs(ctx)
	if err != nil {
		return nil, err
	}

	// Saved postings missing from the full (unfiltered) list have come down.
	// IDs are unique across the board, so every brand is checked against all.
	openIDs := make([]string, len(all))
	brands := slices.Clone(knownBrands)
	for i, j := range all {
		openIDs[i] = j.PostingID()
		if b := Brand(j); !slices.Contains(brands, b) {
			brands = append(brands, b)
		}
	}
	var errs []error
	for _, b := range brands {
		if _, err := scan.ExpireMissing(ctx, b, openIDs); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", b, err))
		}
	}

	// If Block renames a field, every posting would be rejected without saying
	// why; fail loudly instead.
	for _, field := range p.filter.requiredFields() {
		if len(all) > 0 && !slices.ContainsFunc(all, func(j greenhouse.Job) bool { return j.HasField(field) }) {
			return nil, errors.Join(append(errs,
				fmt.Errorf("none of %d postings has a %q field; Block may have renamed it", len(all), field))...)
		}
	}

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
		log.Debug("kept", "title", j.Title, "brand", Brand(j), "location", j.Location.Name)
	}
	log.Info("filtered postings", "postings", len(all), "kept", len(jobs))
	return jobs, errors.Join(errs...)
}

// Brand is the company name a posting is saved under: its "Brands" field, or
// "Block" if it has none.
func Brand(j greenhouse.Job) string {
	if b := clean(j.Field(brandField)); b != "" {
		return b
	}
	return defaultBrand
}

func toJob(j greenhouse.Job, text string) store.NewJob {
	out := store.NewJob{
		CompanyName: Brand(j),
		JobTitle:    clean(j.Title),
		PostingID:   j.PostingID(),
		Link:        "https://block.xyz/careers/jobs/" + j.PostingID(),
	}
	if t, ok := j.Published(); ok {
		d := t.UTC()
		out.PostedDate = &d
	}
	// Block's location is the hub a remote role reports to ("Bay Area, CA,
	// United States of America"), not where the work happens.
	loc := "Remote (US)"
	out.Location = &loc
	salary := salaryRange(j)
	if salary == "" {
		salary = jobtext.SalaryRange(text)
	}
	if salary != "" {
		out.SalaryRange = &salary
	}
	return out
}

// salaryRange spans Block's US pay zones: the lowest minimum to the highest
// maximum, e.g. "$185,200 – $326,800". "" if no zone lists a USD range.
func salaryRange(j greenhouse.Job) string {
	lo, hi := math.Inf(1), 0.0
	for _, f := range salaryFields {
		unit, min, max, ok := j.CurrencyRange(f)
		if !ok || !strings.EqualFold(unit, "USD") || min <= 0 {
			continue
		}
		lo, hi = math.Min(lo, min), math.Max(hi, max)
	}
	if hi == 0 {
		return ""
	}
	return "$" + commas(int(lo)) + " – $" + commas(int(hi))
}

func commas(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// Filter holds the rules in Criteria.
type Filter struct {
	Functions        []string
	TitlePrefixes    []string
	TitleExcludes    []string
	RemoteOnly       bool
	Countries        []string
	MaxYearsRequired int
}

func (f Filter) requiredFields() []string {
	var out []string
	if len(f.Functions) > 0 {
		out = append(out, functionField)
	}
	if f.RemoteOnly {
		out = append(out, remoteField)
	}
	return out
}

// Check returns why the posting was rejected, or "" to keep it. text is the
// description as plain text.
func (f Filter) Check(j greenhouse.Job, text string) string {
	title := clean(j.Title)
	location := clean(j.Location.Name)

	if len(f.Functions) > 0 {
		fn := j.Field(functionField)
		if !slices.ContainsFunc(f.Functions, func(want string) bool { return strings.EqualFold(want, fn) }) {
			return fmt.Sprintf("function is %q", fn)
		}
	}
	if jobtext.StartsWithAnyWordFold(title, f.TitlePrefixes...) == "" {
		return "title doesn't start with an allowed title"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	if f.RemoteOnly && !strings.EqualFold(j.Field(remoteField), "true") {
		return "not open to remote"
	}
	if len(f.Countries) > 0 && jobtext.ContainsAnyWordFold(location, f.Countries...) == "" {
		return fmt.Sprintf("location %q isn't in %s", location, strings.Join(f.Countries, ", "))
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
