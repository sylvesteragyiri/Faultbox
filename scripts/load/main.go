// Command load puts the D15 reference workload (docs/product/decisions.md) on
// a running Faultbox server and checks the answers against its targets:
// 20 events a second with bursts of 200, five people on the dashboard, and a
// database that already holds a million events.
//
//	go run ./scripts/load prepare -db load.db                       # 1,000,000 events; about 22 GB
//	go run ./scripts/load prepare -db load.db -events 0 -outgoing 10    # adds outgoing calls to it
//	go run ./scripts/load run -target load.db.json -url http://localhost:8080 -outgoing 10
//
// prepare writes the database and, next to it, a .json file with the API
// keys and the login that run needs. Start the server on that database with
// the limits you want to test, then run. Read the server's memory where it
// runs (docs/operations/load-testing.md). -outgoing is how many of the ten
// projects call 200 hosts, the most Faultbox keeps per project; 0 leaves
// outgoing calls out. -requests is how many answer 2,000 routes, the most
// Faultbox keeps per project and day, on three app servers each.
//
// Use it on a server of your own that nothing else depends on.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ok, err := command(ctx, os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "load:", err)
	}
	if err != nil || !ok {
		stop()
		os.Exit(1) //nolint:gocritic // stop was called
	}
}

var errUsage = errors.New("usage: load prepare -db FILE [flags] | load run -target FILE -url URL [flags]")

func command(ctx context.Context, args []string) (ok bool, err error) {
	if len(args) == 0 {
		return false, errUsage
	}
	fs := flag.NewFlagSet("load "+args[0], flag.ContinueOnError)
	outgoing := fs.Int("outgoing", 0, "projects that make outgoing calls (0 to 10)")
	hosts := fs.Int("hosts", store.OutgoingHostCap, "hosts each of them calls")
	requests := fs.Int("requests", 0, "projects that report the requests they answer (0 to 10)")
	routes := fs.Int("routes", store.RequestRouteCap, "routes each of them answers")
	switch args[0] {
	case "prepare":
		db := fs.String("db", "", "database to fill")
		events := fs.Int("events", 1_000_000, "events to store; 0 keeps the events of an already prepared database")
		if err := fs.Parse(args[1:]); err != nil {
			return false, err
		}
		if err := checkOutgoing(*outgoing, *hosts); err != nil {
			return false, err
		}
		if err := checkRequests(*requests, *routes); err != nil {
			return false, err
		}
		if *db == "" || *events < 0 {
			return false, errUsage
		}
		return true, prepare(ctx, *db, *events, *outgoing, *hosts, *requests, *routes)
	case "run":
		file := fs.String("target", "", "the .json file prepare wrote")
		opt := runOptions{}
		fs.StringVar(&opt.url, "url", "http://localhost:8080", "server to put under load")
		fs.DurationVar(&opt.duration, "duration", 30*time.Minute, "how long")
		fs.IntVar(&opt.rate, "rate", 20, "events a second")
		fs.IntVar(&opt.burstRate, "burst-rate", 200, "events a second in a burst; 0 for no bursts")
		fs.DurationVar(&opt.burstEvery, "burst-every", 5*time.Minute, "time from one burst to the next")
		fs.DurationVar(&opt.burstFor, "burst-for", 30*time.Second, "length of a burst")
		fs.IntVar(&opt.users, "users", 5, "people on the dashboard")
		fs.DurationVar(&opt.think, "think", 2*time.Second, "average time a person looks at a page")
		if err := fs.Parse(args[1:]); err != nil {
			return false, err
		}
		if err := checkOutgoing(*outgoing, *hosts); err != nil {
			return false, err
		}
		if err := checkRequests(*requests, *routes); err != nil {
			return false, err
		}
		if *file == "" || opt.url == "" || opt.duration <= 0 || opt.rate < 1 || opt.burstRate < 0 || opt.users < 0 || opt.think < 0 ||
			opt.burstFor <= 0 || opt.burstEvery < 5*time.Second || opt.burstFor >= opt.burstEvery {
			return false, errUsage
		}
		opt.outgoing, opt.hosts, opt.requests, opt.routes = *outgoing, *hosts, *requests, *routes
		t, err := readTarget(*file)
		if err != nil {
			return false, err
		}
		return run(ctx, t, opt, os.Stdout)
	}
	return false, errUsage
}

func checkOutgoing(projects, hosts int) error {
	if projects < 0 || projects > projectCount {
		return fmt.Errorf("-outgoing must be from 0 to %d", projectCount)
	}
	if hosts < 1 || hosts > 500 {
		return errors.New("-hosts must be from 1 to 500")
	}
	return nil
}

func checkRequests(projects, routes int) error {
	if projects < 0 || projects > projectCount {
		return fmt.Errorf("-requests must be from 0 to %d", projectCount)
	}
	if routes < 1 || routes > 5000 {
		return errors.New("-routes must be from 1 to 5000")
	}
	return nil
}

func prepare(ctx context.Context, db string, events, outgoing, hosts, requests, routes int) error {
	st, err := store.Open(ctx, db)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	file, now := db+".json", time.Now().UTC()
	var t target
	if events > 0 {
		if t, err = prepareEvents(ctx, st, events, now, os.Stderr); err != nil {
			return err
		}
		if err := writeTarget(file, t); err != nil {
			return err
		}
	} else if t, err = readTarget(file); err != nil {
		return fmt.Errorf("-events 0 needs a database prepared before: %w", err)
	}
	if outgoing > 0 {
		if err := prepareOutgoing(ctx, st, t, outgoing, hosts, now, os.Stderr); err != nil {
			return err
		}
	}
	if requests > 0 {
		if err := prepareRequests(ctx, st, t, requests, routes, now, os.Stderr); err != nil {
			return err
		}
	}
	fmt.Printf("Prepared %s; its keys and login are in %s\n", db, file)
	return nil
}
