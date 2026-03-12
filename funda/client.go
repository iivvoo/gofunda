package funda

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	utls "github.com/refraction-networking/utls"
)

const (
	listingBaseURL   = "https://listing-detail-page.funda.io/api/v4/listing/object/nl"
	listingEndpoint  = listingBaseURL + "/%s" // bare ID, used for polling
	tinyIDEndpoint   = listingBaseURL + "/tinyId/%s"
	globalIDEndpoint = listingBaseURL + "/globalId/%s"
	searchURL        = "https://listing-search-wonen.funda.io/_msearch/template"
	searchIndex      = "listings-wonen-searcher-alias-prod"
	searchTemplateID = "search_result_20250805"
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

// Client wraps an http.Client with Funda-specific TLS fingerprinting and headers.
type Client struct {
	http       *http.Client
	transport  *http.Transport
	pollLogger func(id, status int)
}

// SetPollLogger sets a callback that is invoked for every skipped ID during
// PollNewListings, receiving the ID and HTTP status code. Pass nil to disable.
func (c *Client) SetPollLogger(fn func(id, status int)) {
	c.pollLogger = fn
}

// Reset replaces the underlying HTTP transport and client with fresh ones,
// discarding all cached connections and state. Use this after persistent
// errors to ensure a clean slate before retrying.
func (c *Client) Reset() {
	t := newTransport()
	c.transport = t
	c.http = &http.Client{Transport: t, Timeout: 30 * time.Second}
}

// NewClient creates a Client whose TLS handshake matches the Funda Android app.
func NewClient() *Client {
	t := newTransport()
	return &Client{
		http:      &http.Client{Transport: t, Timeout: 30 * time.Second},
		transport: t,
	}
}

func newTransport() *http.Transport {
	spec := fundaSpec()
	return &http.Transport{
		DisableCompression: true, // we send Accept-Encoding manually
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			tcpConn, err := (&net.Dialer{Timeout: 30 * time.Second}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			tlsConn := utls.UClient(tcpConn, &utls.Config{ServerName: host}, utls.HelloCustom)
			if err := tlsConn.ApplyPreset(spec); err != nil {
				tcpConn.Close()
				return nil, err
			}
			if err := tlsConn.Handshake(); err != nil {
				tcpConn.Close()
				return nil, err
			}
			return tlsConn, nil
		},
	}
}

// Get performs a GET request with listing headers and transparent gzip decompression.
// Returns the response body, HTTP status code, and any error.
func (c *Client) Get(ctx context.Context, url string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header = listingHeaders()
	return c.do(req)
}

// Post performs a POST request with transparent gzip decompression.
// When forSearch is true, search headers are used; otherwise listing headers.
func (c *Client) Post(ctx context.Context, url string, body []byte, forSearch bool) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	if forSearch {
		req.Header = searchHeaders()
	} else {
		req.Header = listingHeaders()
	}
	return c.do(req)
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
	if isTiny && status == http.StatusNotFound {
		body, status, err = c.Get(ctx, fmt.Sprintf(globalIDEndpoint, id))
		if err != nil {
			return nil, err
		}
	}

	if status != http.StatusOK {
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
	if status != http.StatusOK {
		return nil, fmt.Errorf("search: unexpected status %d", status)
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

			if status == http.StatusTooManyRequests {
				// Back off and retry the same ID; do not advance the miss counter.
				if c.pollLogger != nil {
					c.pollLogger(currentID, status)
				}
				select {
				case <-time.After(5 * time.Second):
				case <-ctx.Done():
					return
				}
				continue
			}

			if status != http.StatusOK {
				if c.pollLogger != nil {
					c.pollLogger(currentID, status)
				}
				consecutiveMisses++
				currentID++
				continue
			}

			consecutiveMisses = 0

			if offeringType != "" {
				var envelope struct {
					OfferingType string `json:"OfferingType"`
				}
				if err := json.Unmarshal(body, &envelope); err == nil {
					expected := "Sale"
					if offeringType == "rent" {
						expected = "Rental"
					}
					if envelope.OfferingType != expected {
						currentID++
						continue
					}
				}
			}

			select {
			case ch <- PollResult{ID: currentID, Body: body}:
			case <-ctx.Done():
				return
			}
			currentID++

			if delay > 0 {
				select {
				case <-time.After(delay):
				case <-ctx.Done():
					return
				}
			}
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
		params["selected_area"] = p.Location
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
						Status      string            `json:"status"`					} `json:"_source"`
				} `json:"hits"`
			} `json:"hits"`
		} `json:"responses"`
	}

	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("search: parse response: %w", err)
	}

	if len(resp.Responses) == 0 {
		return nil, nil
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

// do executes a prepared request, handling gzip-decompression transparently.
func (c *Client) do(req *http.Request) ([]byte, int, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	var reader io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		gr, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, resp.StatusCode, fmt.Errorf("gzip: %w", err)
		}
		defer gr.Close()
		reader = gr
	}

	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

// fundaSpec returns a utls ClientHelloSpec matching the Funda Android app JA3.
func fundaSpec() *utls.ClientHelloSpec {
	return &utls.ClientHelloSpec{
		TLSVersMin: utls.VersionTLS12,
		TLSVersMax: utls.VersionTLS13,
		CipherSuites: []uint16{
			0x1303, 0x1301, 0x1302, // TLS 1.3
			0xCCA9, 0xCCA8, // ECDHE ChaCha20
			0xC02B, 0xC02F, 0xC02C, 0xC030, // ECDHE GCM
			0xC009, 0xC013, 0xC00A, 0xC014, // ECDHE CBC
			0x009C, 0x009D, 0x002F, 0x0035, // RSA
		},
		CompressionMethods: []uint8{0},
		Extensions: []utls.TLSExtension{
			&utls.SNIExtension{},
			&utls.ExtendedMasterSecretExtension{},
			&utls.RenegotiationInfoExtension{},
			&utls.SupportedCurvesExtension{
				Curves: []utls.CurveID{utls.X25519, utls.CurveP256, utls.CurveP384},
			},
			&utls.SupportedPointsExtension{
				SupportedPoints: []byte{0},
			},
			&utls.SessionTicketExtension{},
			&utls.SignatureAlgorithmsExtension{
				SupportedSignatureAlgorithms: []utls.SignatureScheme{
					utls.ECDSAWithP256AndSHA256,
					utls.PSSWithSHA256,
					utls.PKCS1WithSHA256,
					utls.ECDSAWithP384AndSHA384,
					utls.PSSWithSHA384,
					utls.PKCS1WithSHA384,
					utls.PSSWithSHA512,
					utls.PKCS1WithSHA512,
				},
			},
			&utls.KeyShareExtension{
				KeyShares: []utls.KeyShare{{Group: utls.X25519}},
			},
			&utls.PSKKeyExchangeModesExtension{
				Modes: []uint8{utls.PskModeDHE},
			},
			&utls.SupportedVersionsExtension{
				Versions: []uint16{utls.VersionTLS13, utls.VersionTLS12},
			},
		},
	}
}

// listingHeaders generates headers for listing-detail-page requests.
func listingHeaders() http.Header {
	traceID := strconv.FormatInt(rand.Int63n(9e18)+1e18, 10)
	parentID := strconv.FormatInt(rand.Int63n(9e15)+1e15, 16)
	tid := strconv.FormatInt(time.Now().Unix(), 16) + "00000000"

	return http.Header{
		"User-Agent":                  {"Dart/3.9 (dart:io)"},
		"X-Datadog-Sampling-Priority": {"0"},
		"X-Datadog-Origin":            {"rum"},
		"Tracestate":                  {fmt.Sprintf("dd=s:0;o:rum;p:%s", parentID)},
		"Accept-Encoding":             {"gzip"},
		"X-Datadog-Parent-Id":         {traceID},
		"X-Funda-App-Platform":        {"android"},
		"Content-Type":                {"application/json"},
		"Traceparent":                 {fmt.Sprintf("00-%s%s-%s-00", tid, traceID[:16], parentID)},
	}
}

// searchHeaders generates headers for search/GraphQL requests.
func searchHeaders() http.Header {
	traceID := strconv.FormatInt(rand.Int63n(9e18)+1e18, 10)
	parentID := strconv.FormatInt(rand.Int63n(9e15)+1e15, 16)
	tid := strconv.FormatInt(time.Now().Unix(), 16) + "00000000"

	return http.Header{
		"User-Agent":                  {"Dart/3.9 (dart:io)"},
		"X-Datadog-Sampling-Priority": {"0"},
		"X-Datadog-Origin":            {"rum"},
		"Tracestate":                  {fmt.Sprintf("dd=s:0;o:rum;p:%s", parentID)},
		"Accept-Encoding":             {"gzip"},
		"X-Datadog-Parent-Id":         {traceID},
		"Content-Type":                {"application/json"},
		"Traceparent":                 {fmt.Sprintf("00-%s%s-%s-00", tid, traceID[:16], parentID)},
		"Referer":                     {"https://www.funda.nl/"},
		"Accept":                      {"*/*"},
	}
}
