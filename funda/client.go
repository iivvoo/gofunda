package funda

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
)

const (
	listingBaseURL   = "https://listing-detail-page.funda.io/api/v4/listing/object/nl"
	listingEndpoint  = listingBaseURL + "/%s" // bare ID, used for polling
	tinyIDEndpoint   = listingBaseURL + "/tinyId/%s"
	globalIDEndpoint = listingBaseURL + "/globalId/%s"
	searchURL        = "https://listing-search-wonen.funda.io/_msearch/template"
	searchIndex      = "listings-wonen-searcher-alias-prod"
	searchTemplateID = "search_result_20260227"
	pageSize         = 15
)

// SearchParams controls the search query filters.
type SearchParams struct {
	Location     []string // city/area names, e.g. ["amsterdam"]
	OfferingType string   // "buy" (default) or "rent"
	PriceMin     int      // minimum price in euros (0 = no limit)
	PriceMax     int      // maximum price in euros (0 = no limit)
	AreaMin      int      // minimum living area m² (0 = no limit)
	AreaMax      int      // maximum living area m² (0 = no limit)
	ObjectType   []string // e.g. ["house","apartment"]; nil = default
	EnergyLabel  []string // e.g. ["A","A+","A++"]; nil = no filter
	RadiusKm     int      // search radius in km from a single Location (valid: 1,2,5,10,15,30,50; 0 = disabled)
	Sort         string   // "newest","oldest","price_asc","price_desc","area_asc","area_desc","plot_desc","city","postcode"
	Page         int      // 0-indexed page number
	Availability []string // e.g. ["available","negotiations","sold"]; nil = ["available","negotiations"]; "sold" is mapped to "unavailable" (API terminology)
}

// SearchResult holds a single search hit.
type SearchResult struct {
	GlobalID          int
	Title             string // "StreetName HouseNumber"
	StreetName        string
	HouseNumber       string
	HouseNumberSuffix string
	City              string
	Postcode          string
	Province          string
	Neighbourhood     string
	Price             int
	PriceCondition    string // "kosten_koper" (k.k.) or "vrij_op_naam" (v.o.n.)
	LivingArea        int
	PlotArea          int
	Bedrooms          int
	Rooms             int
	EnergyLabel       string
	ObjectType        string
	OfferingType      string // "buy" or "rent"
	Availability      string // "available", "negotiations", or "sold" (API value "unavailable" is normalised back to "sold")
	ConstructionType  string
	PublishDate       string
	DetailURL         string // relative URL, e.g. "/detail/koop/amsterdam/..."
	Agent             SearchAgent
	Photos            []string
}

// SearchAgent holds broker info from a search hit.
type SearchAgent struct {
	ID          int
	Name        string
	Association string // e.g. "NVM"
}

// fingerprintPool mirrors pyfunda's FINGERPRINT_POOL — tried in order on bot-block responses.
// okhttp4_android_13 leads since it's the closest profile to a Dart/Flutter Android app.
var fingerprintPool = []profiles.ClientProfile{
	profiles.Okhttp4Android13,
	profiles.Safari_IOS_15_5,
	profiles.Safari_15_6_1,
	profiles.Chrome_120,
	profiles.Firefox_120,
}

func newTLSClient(profile profiles.ClientProfile) tls_client.HttpClient {
	tc, err := tls_client.NewHttpClient(
		tls_client.NewNoopLogger(),
		tls_client.WithClientProfile(profile),
		tls_client.WithTimeoutSeconds(30),
	)
	if err != nil {
		panic(fmt.Sprintf("funda: failed to create TLS client: %v", err))
	}
	return tc
}

// Client wraps a bogdanfinn TLS client with Funda-specific headers and fingerprint rotation.
type Client struct {
	mu         sync.Mutex
	tc         tls_client.HttpClient
	profileIdx int
	pollLogger func(id, status int)
}

// SetPollLogger sets a callback that is invoked for every skipped ID during
// PollNewListings, receiving the ID and HTTP status code. Pass nil to disable.
func (c *Client) SetPollLogger(fn func(id, status int)) {
	c.pollLogger = fn
}

// Reset recreates the TLS client with the same profile, discarding cached connections.
func (c *Client) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tc = newTLSClient(fingerprintPool[c.profileIdx])
}

// rotateProfile advances to the next fingerprint in the pool and recreates the client.
func (c *Client) rotateProfile() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.profileIdx = (c.profileIdx + 1) % len(fingerprintPool)
	c.tc = newTLSClient(fingerprintPool[c.profileIdx])
}

// NewClient creates a Client using the first fingerprint in the pool.
func NewClient() *Client {
	return &Client{tc: newTLSClient(fingerprintPool[0])}
}

// Get performs a GET request with listing headers and transparent gzip decompression.
// Returns the response body, HTTP status code, and any error.
func (c *Client) Get(ctx context.Context, url string) ([]byte, int, error) {
	return c.doWithRetry(func() (*fhttp.Request, error) {
		req, err := fhttp.NewRequestWithContext(ctx, fhttp.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header = listingHeaders()
		return req, nil
	})
}

// Post performs a POST request with transparent gzip decompression.
// When forSearch is true, search headers are used; otherwise listing headers.
func (c *Client) Post(ctx context.Context, url string, body []byte, forSearch bool) ([]byte, int, error) {
	return c.doWithRetry(func() (*fhttp.Request, error) {
		req, err := fhttp.NewRequestWithContext(ctx, fhttp.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		if forSearch {
			req.Header = searchHeaders()
		} else {
			req.Header = listingHeaders()
		}
		return req, nil
	})
}

// doWithRetry executes the request built by makeReq, rotating fingerprints on bot-block responses.
func (c *Client) doWithRetry(makeReq func() (*fhttp.Request, error)) ([]byte, int, error) {
	for attempt := 0; attempt <= len(fingerprintPool); attempt++ {
		req, err := makeReq()
		if err != nil {
			return nil, 0, err
		}

		c.mu.Lock()
		tc := c.tc
		c.mu.Unlock()

		raw, status, err := doOnce(tc, req)
		if err != nil {
			if attempt == len(fingerprintPool) {
				return nil, 0, err
			}
			c.rotateProfile()
			continue
		}

		// 403 = Akamai/WAF bot block → rotate fingerprint and retry.
		// 503 = service unavailable → same treatment.
		// 429 = rate limit → caller decides; don't burn fingerprints on it.
		if status != fhttp.StatusForbidden && status != fhttp.StatusServiceUnavailable {
			return raw, status, nil
		}
		if attempt == len(fingerprintPool) {
			return raw, status, nil
		}
		c.rotateProfile()
		time.Sleep(time.Duration(attempt+1) * 100 * time.Millisecond)
	}
	panic("unreachable")
}

func doOnce(tc tls_client.HttpClient, req *fhttp.Request) ([]byte, int, error) {
	resp, err := tc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}

	// fhttp may have already decompressed the body; only attempt gzip if the
	// magic bytes are present (the profile transport sometimes strips Content-Encoding
	// after decompressing, but sometimes leaves it set).
	if len(body) > 1 && body[0] == 0x1f && body[1] == 0x8b {
		gr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, resp.StatusCode, fmt.Errorf("gzip: %w", err)
		}
		defer gr.Close()
		body, err = io.ReadAll(gr)
		if err != nil {
			return nil, resp.StatusCode, err
		}
	}

	return body, resp.StatusCode, nil
}

// GetListing fetches a listing by ID. IDs with 8+ digits are treated as tinyIds;
// if a tinyId lookup returns 404 the globalId endpoint is tried as a fallback.
func (c *Client) GetListing(ctx context.Context, id string) ([]byte, error) {
	isTiny := len(id) >= 8
	var url string
	if isTiny {
		url = fmt.Sprintf(tinyIDEndpoint, id)
	} else {
		url = fmt.Sprintf(globalIDEndpoint, id)
	}

	body, status, err := c.Get(ctx, url)
	if err != nil {
		return nil, err
	}

	// Fallback: tinyId 404 → try globalId
	if isTiny && status == fhttp.StatusNotFound {
		body, status, err = c.Get(ctx, fmt.Sprintf(globalIDEndpoint, id))
		if err != nil {
			return nil, err
		}
	}

	if status != fhttp.StatusOK {
		return nil, fmt.Errorf("listing %s: unexpected status %d", id, status)
	}
	return body, nil
}

// SearchListings searches Funda's Elasticsearch index with the given filters.
func (c *Client) SearchListings(ctx context.Context, p SearchParams) ([]SearchResult, error) {
	body, err := buildSearchBody(p)
	if err != nil {
		return nil, err
	}

	raw, status, err := c.Post(ctx, searchURL, body, true)
	if err != nil {
		return nil, err
	}
	if status != fhttp.StatusOK {
		snippet := raw
		if len(snippet) > 500 {
			snippet = snippet[:500]
		}
		return nil, fmt.Errorf("search: status %d: %s", status, snippet)
	}

	return parseSearchResponse(raw)
}

// GetLatestID returns the highest GlobalID currently in Funda's search index.
// Useful as a starting point for polling new listings by ID.
func (c *Client) GetLatestID(ctx context.Context) (int, error) {
	results, err := c.SearchListings(ctx, SearchParams{
		OfferingType: "buy",
		Sort:         "newest",
	})
	if err != nil {
		return 0, err
	}
	if len(results) == 0 {
		return 0, fmt.Errorf("get_latest_id: no results returned")
	}
	max := results[0].GlobalID
	for _, r := range results[1:] {
		if r.GlobalID > max {
			max = r.GlobalID
		}
	}
	return max, nil
}

// PollResult is emitted by PollNewListings for each listing found.
type PollResult struct {
	ID   int
	Body []byte
}

// PollNewListings scans for new listings by incrementing GlobalIDs sequentially,
// querying the detail API directly. This catches listings before Elasticsearch
// indexes them. It is a finite scan: it starts at sinceID+1 and terminates
// after maxConsecutiveMisses consecutive non-200 responses (429 rate-limit
// responses are retried after a 5s pause without counting as a miss). Pass
// offeringType "buy" or "rent" to filter; empty string returns all. delay is
// inserted between each request to avoid rate limiting; 200ms is a reasonable
// starting point. The returned channel is closed when the scan completes.
// Cancel ctx to stop early (useful for low starting IDs with high miss
// thresholds).
func (c *Client) PollNewListings(ctx context.Context, sinceID, maxConsecutiveMisses int, offeringType string, delay time.Duration) <-chan PollResult {
	ch := make(chan PollResult)
	go func() {
		defer close(ch)
		consecutiveMisses := 0
		currentID := sinceID + 1
		for consecutiveMisses < maxConsecutiveMisses {
			select {
			case <-ctx.Done():
				return
			default:
			}

			url := fmt.Sprintf(listingEndpoint, strconv.Itoa(currentID))
			body, status, err := c.Get(ctx, url)
			if err != nil {
				if c.pollLogger != nil {
					c.pollLogger(currentID, 0)
				}
				consecutiveMisses++
				currentID++
				continue
			}

			if status == fhttp.StatusTooManyRequests {
				// Back off and retry the same ID; do not advance the miss counter.
				if c.pollLogger != nil {
					c.pollLogger(currentID, status)
				}
				time.Sleep(5 * time.Second)
				continue
			}

			if status != fhttp.StatusOK {
				if c.pollLogger != nil {
					c.pollLogger(currentID, status)
				}
				consecutiveMisses++
				currentID++
				time.Sleep(delay)
				continue
			}

			consecutiveMisses = 0

			if offeringType != "" {
				var offering struct {
					OfferingType string `json:"OfferingType"`
				}
				if err := json.Unmarshal(body, &offering); err == nil && offering.OfferingType != offeringType {
					currentID++
					time.Sleep(delay)
					continue
				}
			}

			select {
			case ch <- PollResult{ID: currentID, Body: body}:
			case <-ctx.Done():
				return
			}
			currentID++
			time.Sleep(delay)
		}
	}()
	return ch
}

// buildSearchBody constructs the NDJSON request for _msearch/template.
func buildSearchBody(p SearchParams) ([]byte, error) {
	if p.OfferingType == "" {
		p.OfferingType = "buy"
	}
	objectType := p.ObjectType
	if len(objectType) == 0 {
		objectType = []string{"house", "apartment"}
	}
	availability := make([]string, 0, len(p.Availability))
	for _, v := range p.Availability {
		if v == "sold" {
			availability = append(availability, "unavailable")
		} else {
			availability = append(availability, v)
		}
	}
	if len(availability) == 0 {
		availability = []string{"available", "negotiations"}
	}

	params := map[string]any{
		"availability":     availability,
		"type":             []string{"single"},
		"zoning":           []string{"residential"},
		"object_type":      objectType,
		"publication_date": map[string]any{"no_preference": true},
		"offering_type":    p.OfferingType,
		"page":             map[string]any{"from": p.Page * pageSize},
		"sort":             buildSort(p.Sort),
	}

	if len(p.Location) == 1 && p.RadiusKm > 0 {
		params["radius_search"] = map[string]any{
			"index": "geo-wonen-alias-prod",
			"id":    strings.ToLower(strings.ReplaceAll(p.Location[0], " ", "-")) + "-0",
			"path":  fmt.Sprintf("area_with_radius.%d", snapRadius(p.RadiusKm)),
		}
	} else if len(p.Location) > 0 {
		lower := make([]string, len(p.Location))
		for i, loc := range p.Location {
			lower[i] = strings.ToLower(loc)
		}
		params["selected_area"] = lower
	}

	if len(p.EnergyLabel) > 0 {
		params["energy_label"] = p.EnergyLabel
	}

	if p.PriceMin > 0 || p.PriceMax > 0 {
		priceKey := "selling_price"
		if p.OfferingType == "rent" {
			priceKey = "rent_price"
		}
		r := map[string]any{}
		if p.PriceMin > 0 {
			r["from"] = p.PriceMin
		}
		if p.PriceMax > 0 {
			r["to"] = p.PriceMax
		}
		params["price"] = map[string]any{priceKey: r}
	}

	if p.AreaMin > 0 || p.AreaMax > 0 {
		r := map[string]any{}
		if p.AreaMin > 0 {
			r["from"] = p.AreaMin
		}
		if p.AreaMax > 0 {
			r["to"] = p.AreaMax
		}
		params["floor_area"] = r
	}

	var buf bytes.Buffer
	// Line 1: index
	if err := json.NewEncoder(&buf).Encode(map[string]string{"index": searchIndex}); err != nil {
		return nil, err
	}
	// Line 2: template + params
	line2 := map[string]any{"id": searchTemplateID, "params": params}
	if err := json.NewEncoder(&buf).Encode(line2); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

var sortMap = map[string][2]string{
	"newest":     {"publish_date_utc", "desc"},
	"oldest":     {"publish_date_utc", "asc"},
	"price_asc":  {"price.selling_price", "asc"},
	"price_desc": {"price.selling_price", "desc"},
	"area_asc":   {"floor_area", "asc"},
	"area_desc":  {"floor_area", "desc"},
	"plot_desc":  {"plot_area", "desc"},
	"city":       {"address.city", "asc"},
	"postcode":   {"address.postal_code", "asc"},
}

func buildSort(s string) map[string]any {
	if v, ok := sortMap[s]; ok {
		return map[string]any{"field": v[0], "order": v[1]}
	}
	return map[string]any{"field": nil, "order": nil}
}

var validRadii = []int{1, 2, 5, 10, 15, 30, 50}

// snapRadius returns the nearest valid radius value accepted by the geo index.
func snapRadius(km int) int {
	nearest := validRadii[0]
	minDiff := abs(km - nearest)
	for _, r := range validRadii[1:] {
		if d := abs(km - r); d < minDiff {
			minDiff = d
			nearest = r
		}
	}
	return nearest
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// parseSearchResponse extracts SearchResults from the Elasticsearch response.
func parseSearchResponse(data []byte) ([]SearchResult, error) {
	var resp struct {
		Responses []struct {
			Hits struct {
				Hits []struct {
					ID     string `json:"_id"`
					Source struct {
						Address struct {
							StreetName        string `json:"street_name"`
							HouseNumber       string `json:"house_number"`
							HouseNumberSuffix string `json:"house_number_suffix"`
							City              string `json:"city"`
							PostalCode        string `json:"postal_code"`
							Province          string `json:"province"`
							Neighbourhood     string `json:"neighbourhood"`
						} `json:"address"`
						Price struct {
							SellingPrice          []int  `json:"selling_price"`
							RentPrice             []int  `json:"rent_price"`
							SellingPriceCondition string `json:"selling_price_condition"`
							RentPriceCondition    string `json:"rent_price_condition"`
						} `json:"price"`
						FloorArea     []int `json:"floor_area"`
						PlotAreaRange struct {
							Gte int `json:"gte"`
						} `json:"plot_area_range"`
						Bedrooms         int      `json:"number_of_bedrooms"`
						Rooms            int      `json:"number_of_rooms"`
						EnergyLabel      string   `json:"energy_label"`
						ObjectType       string   `json:"object_type"`
						OfferingType     []string `json:"offering_type"`
						ConstructionType string   `json:"construction_type"`
						PublishDate      string   `json:"publish_date"`
						DetailURL        string   `json:"object_detail_page_relative_url"`
						Agent            []struct {
							ID          int    `json:"id"`
							Name        string `json:"name"`
							Association string `json:"association"`
						} `json:"agent"`
						ThumbnailID []json.RawMessage `json:"thumbnail_id"`
						Status      string            `json:"status"`
					} `json:"_source"`
				} `json:"hits"`
			} `json:"hits"`
		} `json:"responses"`
	}

	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("search: parse response: %w", err)
	}

	if len(resp.Responses) == 0 {
		return nil, fmt.Errorf("search: no responses in body: %.500s", data)
	}

	// Surface Elasticsearch-level errors (e.g. unknown template ID).
	var errResp struct {
		Responses []struct {
			Error *struct {
				Type         string `json:"type"`
				Reason       string `json:"reason"`
				FailedShards []struct {
					Reason struct {
						Type   string `json:"type"`
						Reason string `json:"reason"`
					} `json:"reason"`
				} `json:"failed_shards"`
			} `json:"error"`
		} `json:"responses"`
	}
	if json.Unmarshal(data, &errResp) == nil && len(errResp.Responses) > 0 && errResp.Responses[0].Error != nil {
		e := errResp.Responses[0].Error
		detail := ""
		if len(e.FailedShards) > 0 {
			r := e.FailedShards[0].Reason
			detail = fmt.Sprintf(" (shard: %s: %s)", r.Type, r.Reason)
		}
		return nil, fmt.Errorf("search: elasticsearch error: %s: %s%s", e.Type, e.Reason, detail)
	}

	hits := resp.Responses[0].Hits.Hits
	results := make([]SearchResult, 0, len(hits))
	for _, h := range hits {
		gid, _ := strconv.Atoi(h.ID)
		price := 0
		if len(h.Source.Price.SellingPrice) > 0 {
			price = h.Source.Price.SellingPrice[0]
		} else if len(h.Source.Price.RentPrice) > 0 {
			price = h.Source.Price.RentPrice[0]
		}
		area := 0
		if len(h.Source.FloorArea) > 0 {
			area = h.Source.FloorArea[0]
		}
		raw := h.Source.ThumbnailID
		if len(raw) > 5 {
			raw = raw[:5]
		}
		photos := make([]string, len(raw))
		for i, r := range raw {
			photos[i] = string(bytes.Trim(r, `"`))
		}

		title := h.Source.Address.StreetName
		if h.Source.Address.HouseNumber != "" {
			title += " " + h.Source.Address.HouseNumber
		}

		priceCondition := h.Source.Price.SellingPriceCondition
		if priceCondition == "" {
			priceCondition = h.Source.Price.RentPriceCondition
		}

		offeringType := ""
		if len(h.Source.OfferingType) > 0 {
			offeringType = h.Source.OfferingType[0]
		}

		availability := h.Source.Status
		if availability == "unavailable" {
			availability = "sold"
		}

		var agent SearchAgent
		if len(h.Source.Agent) > 0 {
			a := h.Source.Agent[0]
			agent = SearchAgent{ID: a.ID, Name: a.Name, Association: a.Association}
		}

		results = append(results, SearchResult{
			GlobalID:          gid,
			Title:             title,
			StreetName:        h.Source.Address.StreetName,
			HouseNumber:       h.Source.Address.HouseNumber,
			HouseNumberSuffix: h.Source.Address.HouseNumberSuffix,
			City:              h.Source.Address.City,
			Postcode:          h.Source.Address.PostalCode,
			Province:          h.Source.Address.Province,
			Neighbourhood:     h.Source.Address.Neighbourhood,
			Price:             price,
			PriceCondition:    priceCondition,
			LivingArea:        area,
			PlotArea:          h.Source.PlotAreaRange.Gte,
			Bedrooms:          h.Source.Bedrooms,
			Rooms:             h.Source.Rooms,
			EnergyLabel:       h.Source.EnergyLabel,
			ObjectType:        h.Source.ObjectType,
			OfferingType:      offeringType,
			Availability:      availability,
			ConstructionType:  h.Source.ConstructionType,
			PublishDate:       h.Source.PublishDate,
			DetailURL:         h.Source.DetailURL,
			Agent:             agent,
			Photos:            photos,
		})
	}
	return results, nil
}

// listingHeaders generates headers matching the Funda Android app for listing-detail requests.
// Header order matches observed app traffic exactly.
func listingHeaders() fhttp.Header {
	traceID := strconv.FormatInt(rand.Int63n(9e18)+1e18, 10)
	parentID := strconv.FormatInt(rand.Int63n(9e15)+1e15, 16)
	tid := strconv.FormatInt(time.Now().Unix(), 16) + "00000000"

	return fhttp.Header{
		"User-Agent":                  {"Dart/3.9 (dart:io)"},
		"X-Datadog-Sampling-Priority": {"0"},
		"X-Datadog-Origin":            {"rum"},
		"Tracestate":                  {fmt.Sprintf("dd=s:0;o:rum;p:%s", parentID)},
		"Accept-Encoding":             {"gzip"},
		"X-Datadog-Parent-Id":         {traceID},
		"X-Funda-App-Platform":        {"android"},
		"Content-Type":                {"application/json"},
		"Traceparent":                 {fmt.Sprintf("00-%s%s-%s-00", tid, traceID[:16], parentID)},
		fhttp.HeaderOrderKey: {
			"user-agent",
			"x-datadog-sampling-priority",
			"x-datadog-origin",
			"tracestate",
			"accept-encoding",
			"x-datadog-parent-id",
			"x-funda-app-platform",
			"content-type",
			"traceparent",
		},
	}
}

// searchHeaders generates headers matching the Funda Android app for search requests.
// Header order matches observed app traffic exactly.
func searchHeaders() fhttp.Header {
	traceID := strconv.FormatInt(rand.Int63n(9e18)+1e18, 10)
	parentID := strconv.FormatInt(rand.Int63n(9e15)+1e15, 16)
	tid := strconv.FormatInt(time.Now().Unix(), 16) + "00000000"

	return fhttp.Header{
		"User-Agent":                  {"Dart/3.9 (dart:io)"},
		"X-Datadog-Sampling-Priority": {"0"},
		"X-Datadog-Origin":            {"rum"},
		"Tracestate":                  {fmt.Sprintf("dd=s:0;o:rum;p:%s", parentID)},
		"Accept-Encoding":             {"gzip"},
		"X-Datadog-Parent-Id":         {traceID},
		"Content-Type":                {"application/json"},
		"Referer":                     {"https://www.funda.nl/"},
		"Accept":                      {"application/json"},
		"Traceparent":                 {fmt.Sprintf("00-%s%s-%s-00", tid, traceID[:16], parentID)},
		fhttp.HeaderOrderKey: {
			"user-agent",
			"x-datadog-sampling-priority",
			"x-datadog-origin",
			"tracestate",
			"accept-encoding",
			"x-datadog-parent-id",
			"content-type",
			"referer",
			"accept",
			"traceparent",
		},
	}
}
