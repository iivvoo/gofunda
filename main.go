package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/iivvoo/gofunda/funda"
)

const usage = `Usage: gofunda <command> [options]

Commands:
  search     Search listings
  listing    Fetch a single listing by ID (prints raw JSON)
  latest-id  Print the highest listing ID currently in the search index
  poll       Scan for new listings by incrementing IDs, bypassing Elasticsearch

`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(1)
	}

	switch os.Args[1] {
	case "search":
		runSearch(os.Args[2:])
	case "listing":
		runListing(os.Args[2:])
	case "latest-id":
		runLatestID()
	case "poll":
		runPoll(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n%s", os.Args[1], usage)
		os.Exit(1)
	}
}

func runSearch(args []string) {
	fs := flag.NewFlagSet("search", flag.ExitOnError)
	location := fs.String("location", "amsterdam", "city/area name; comma-separate for multiple")
	offeringType := fs.String("type", "buy", "buy or rent")
	sort := fs.String("sort", "newest", "newest|oldest|price_asc|price_desc|area_asc|area_desc|plot_desc|city|postcode")
	priceMin := fs.Int("price-min", 0, "minimum price in euros (0 = no limit)")
	priceMax := fs.Int("price-max", 0, "maximum price in euros (0 = no limit)")
	areaMin := fs.Int("area-min", 0, "minimum living area m² (0 = no limit)")
	areaMax := fs.Int("area-max", 0, "maximum living area m² (0 = no limit)")
	energyLabel := fs.String("energy-label", "", "energy labels, comma-separated (e.g. A,A+,A++)")
	radius := fs.Int("radius", 0, "search radius in km from a single location (valid: 1,2,5,10,15,30,50)")
	page := fs.Int("page", 0, "page number, 0-indexed, 15 results per page")
	availability := fs.String("availability", "", "availability filter, comma-separated: available,negotiations,sold (default: available,negotiations)")
	fs.Parse(args)

	locations := strings.Split(*location, ",")
	for i := range locations {
		locations[i] = strings.TrimSpace(locations[i])
	}

	client := funda.NewClient()
	ctx := context.Background()

	var energyLabels []string
	if *energyLabel != "" {
		for _, l := range strings.Split(*energyLabel, ",") {
			energyLabels = append(energyLabels, strings.TrimSpace(l))
		}
	}

	var availabilities []string
	if *availability != "" {
		for _, a := range strings.Split(*availability, ",") {
			availabilities = append(availabilities, strings.TrimSpace(a))
		}
	}

	results, err := client.SearchListings(ctx, funda.SearchParams{
		Location:     locations,
		OfferingType: *offeringType,
		Sort:         *sort,
		PriceMin:     *priceMin,
		PriceMax:     *priceMax,
		AreaMin:      *areaMin,
		AreaMax:      *areaMax,
		EnergyLabel:  energyLabels,
		RadiusKm:     *radius,
		Page:         *page,
		Availability: availabilities,
	})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("Found %d listings:\n\n", len(results))
	for i, r := range results {
		fmt.Printf("%2d. %-35s %s\n", i+1, r.Title, r.City)
		fmt.Printf("    €%d | %dm² | %d bed | %s | ID %d\n",
			r.Price, r.LivingArea, r.Bedrooms, r.EnergyLabel, r.GlobalID)
	}
}

func runLatestID() {
	client := funda.NewClient()
	ctx := context.Background()

	id, err := client.GetLatestID(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(id)
}

func runPoll(args []string) {
	fs := flag.NewFlagSet("poll", flag.ExitOnError)
	sinceID := fs.Int("since-id", 0, "start polling from this ID+1 (default: fetch via latest-id)")
	maxMisses := fs.Int("max-misses", 100, "stop after this many consecutive non-200 responses")
	offeringType := fs.String("type", "", "filter by offering type: buy or rent (default: all)")
	delay := fs.Duration("delay", 200*time.Millisecond, "delay between requests")
	jsonOut := fs.Bool("json", false, "print full JSON for each listing instead of a summary line")
	verbose := fs.Bool("v", false, "print skipped IDs and status codes to stderr")
	fs.Parse(args)

	client := funda.NewClient()
	if *verbose {
		client.SetPollLogger(func(id, status int) {
			fmt.Fprintf(os.Stderr, "  skip ID %d (status %d)\n", id, status)
		})
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	startID := *sinceID
	if startID == 0 {
		fmt.Fprintln(os.Stderr, "fetching latest ID...")
		id, err := client.GetLatestID(ctx)
		if err != nil {
			log.Fatal(err)
		}
		startID = id
		fmt.Fprintf(os.Stderr, "polling from ID %d\n", startID+1)
	}

	for result := range client.PollNewListings(ctx, startID, *maxMisses, *offeringType, *delay) {
		if *jsonOut {
			var v any
			if err := json.Unmarshal(result.Body, &v); err != nil {
				os.Stdout.Write(result.Body)
			} else {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				enc.Encode(v)
			}
			continue
		}

		var listing struct {
			AddressDetails struct {
				Title string `json:"Title"`
				City  string `json:"City"`
			} `json:"AddressDetails"`
			Price struct {
				NumericSellingPrice int `json:"NumericSellingPrice"`
				NumericRentalPrice  int `json:"NumericRentalPrice"`
			} `json:"Price"`
			OfferingType string `json:"OfferingType"`
		}
		if err := json.Unmarshal(result.Body, &listing); err != nil {
			fmt.Fprintf(os.Stderr, "ID %d: parse error: %v\n", result.ID, err)
			continue
		}
		price := listing.Price.NumericSellingPrice
		if price == 0 {
			price = listing.Price.NumericRentalPrice
		}
		fmt.Printf("ID %-10d %-35s %-20s €%d\n",
			result.ID, listing.AddressDetails.Title, listing.AddressDetails.City, price)
	}
}

func runListing(args []string) {
	fs := flag.NewFlagSet("listing", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: gofunda listing <id>\n\n  <id>  tinyId (8+ digits, from funda.nl URL) or globalId (7 digits)\n")
	}
	fs.Parse(args)

	if fs.NArg() < 1 {
		fs.Usage()
		os.Exit(1)
	}

	client := funda.NewClient()
	ctx := context.Background()

	body, err := client.GetListing(ctx, fs.Arg(0))
	if err != nil {
		log.Fatal(err)
	}

	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		os.Stdout.Write(body)
		return
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}
