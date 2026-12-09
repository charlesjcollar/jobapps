package ashby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
)

// DefaultHostedURL is the origin of Ashby's hosted job board pages.
const DefaultHostedURL = "https://jobs.ashbyhq.com"

// HostedClient reads a board from its hosted pages (jobs.ashbyhq.com/<board>)
// instead of the posting API, for companies that have turned the API off (it
// answers 404). The board page embeds every listed posting's title, team and
// location, but not descriptions, pay or dates; Describe fetches a posting's
// own page for its description. robots.txt allows these pages (it disallows
// /api/, which this doesn't use).
type HostedClient struct {
	// BaseURL defaults to DefaultHostedURL; tests point it at a local server.
	BaseURL string
	// Board is the name in the board's URL, e.g. "withcherry".
	Board string
	Web   *web.Client
}

func (c *HostedClient) base() string {
	if c.BaseURL == "" {
		return DefaultHostedURL
	}
	return strings.TrimRight(c.BaseURL, "/")
}

// PostingURL returns a posting's page on the hosted board.
func (c *HostedClient) PostingURL(id string) string {
	return c.base() + "/" + url.PathEscape(c.Board) + "/" + url.PathEscape(id)
}

// hostedBoard is the part of the board page's window.__appData used here.
type hostedBoard struct {
	JobBoard *struct {
		Teams []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"teams"`
		JobPostings *[]struct {
			ID                 string            `json:"id"`
			Title              string            `json:"title"`
			TeamID             string            `json:"teamId"`
			LocationName       string            `json:"locationName"`
			WorkplaceType      string            `json:"workplaceType"`
			EmploymentType     string            `json:"employmentType"`
			SecondaryLocations []json.RawMessage `json:"secondaryLocations"`
		} `json:"jobPostings"`
	} `json:"jobBoard"`
}

// hostedPosting is the part of a posting page's window.__appData used here.
type hostedPosting struct {
	Posting *struct {
		ID                     string   `json:"id"`
		DescriptionHTML        string   `json:"descriptionHtml"`
		SecondaryLocationNames []string `json:"secondaryLocationNames"`
	} `json:"posting"`
}

// Jobs returns every posting listed on the board page, without descriptions
// (see Describe). Department is the posting's team.
func (c *HostedClient) Jobs(ctx context.Context) ([]Job, error) {
	u := c.base() + "/" + url.PathEscape(c.Board)
	var data hostedBoard
	if err := c.appData(ctx, u, &data); err != nil {
		return nil, fmt.Errorf("ashby board page %q: %w", c.Board, err)
	}
	if data.JobBoard == nil || data.JobBoard.JobPostings == nil {
		return nil, fmt.Errorf("ashby board page %q (%s): no job postings in the page data; the page may have changed", c.Board, u)
	}
	teams := map[string]string{}
	for _, t := range data.JobBoard.Teams {
		teams[t.ID] = t.Name
	}
	var out []Job
	for _, p := range *data.JobBoard.JobPostings {
		j := Job{
			ID:             p.ID,
			Title:          p.Title,
			Department:     teams[p.TeamID],
			Team:           teams[p.TeamID],
			EmploymentType: p.EmploymentType,
			Location:       p.LocationName,
			IsListed:       true,
			IsRemote:       p.WorkplaceType == "Remote",
			WorkplaceType:  p.WorkplaceType,
			JobURL:         c.PostingURL(p.ID),
		}
		for _, raw := range p.SecondaryLocations {
			var loc struct {
				LocationName string `json:"locationName"`
			}
			if json.Unmarshal(raw, &loc) == nil && loc.LocationName != "" {
				j.SecondaryLocations = append(j.SecondaryLocations, struct {
					Location string `json:"location"`
				}{loc.LocationName})
			}
		}
		out = append(out, j)
	}
	scan.Logger(ctx).Info("ashby board page", "board", c.Board, "jobs", len(out))
	return out, nil
}

// Describe fetches j's own page and fills in its description.
func (c *HostedClient) Describe(ctx context.Context, j *Job) error {
	u := c.PostingURL(j.ID)
	var data hostedPosting
	if err := c.appData(ctx, u, &data); err != nil {
		return fmt.Errorf("ashby posting %s: %w", j.ID, err)
	}
	if data.Posting == nil {
		return fmt.Errorf("ashby posting %s (%s): no posting in the page data; it may have come down", j.ID, u)
	}
	j.DescriptionHTML = data.Posting.DescriptionHTML
	if len(j.SecondaryLocations) == 0 {
		for _, name := range data.Posting.SecondaryLocationNames {
			j.SecondaryLocations = append(j.SecondaryLocations, struct {
				Location string `json:"location"`
			}{name})
		}
	}
	return nil
}

const appDataMarker = "window.__appData = "

// appData fetches a hosted page and decodes the JSON object assigned to
// window.__appData into v.
func (c *HostedClient) appData(ctx context.Context, u string, v any) error {
	body, err := c.Web.Get(ctx, u)
	if err != nil {
		return err
	}
	page := string(body)
	i := strings.Index(page, appDataMarker)
	if i < 0 {
		return fmt.Errorf("%s: no window.__appData in the page; the page may have changed", u)
	}
	if err := json.NewDecoder(strings.NewReader(page[i+len(appDataMarker):])).Decode(v); err != nil {
		return fmt.Errorf("%s: couldn't read window.__appData: %w", u, err)
	}
	return nil
}
