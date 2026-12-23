package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The D15 pass criteria that can be seen from outside the server. Its memory
// and CPU have to be read where it runs.
const (
	ingestTarget  = 50 * time.Millisecond  // p95
	pageTarget    = 300 * time.Millisecond // p95
	backlogTarget = 60 * time.Second       // after a burst

	// giveUpAfter is how long no event gets an answer before the run ends.
	giveUpAfter = 30 * time.Second
)

type runOptions struct {
	url        string
	duration   time.Duration
	rate       int
	burstRate  int
	burstEvery time.Duration
	burstFor   time.Duration
	users      int
	think      time.Duration
	outgoing   int // projects sending outgoing calls
	hosts      int
	requests   int // projects sending requests, from appServers servers each
	routes     int
}

// The states of the load, which the results are kept apart by.
const (
	steady = "steady" // no burst, nothing left over from one
	burst  = "burst"
	drain  = "after a burst"
)

// timing is the times of one kind of request.
type timing struct {
	took      []time.Duration
	failed    int
	status    map[int]int
	queueFull int // 503s because the queue was full, not for another reason
}

type results struct {
	mu       sync.Mutex
	state    string
	answered time.Time          // when the last event got an answer
	events   map[string]*timing // by state
	batches  timing             // outgoing calls
	requests timing             // batches of requests
	pages    map[string]*timing // by label
	backlogs []time.Duration
	problems []string
}

func (t *timing) add(d time.Duration, status int, ok bool) {
	t.took = append(t.took, d)
	if t.status == nil {
		t.status = map[int]int{}
	}
	t.status[status]++
	if !ok {
		t.failed++
	}
}

func (t *timing) quantile(p int) time.Duration {
	if len(t.took) == 0 {
		return 0
	}
	slices.Sort(t.took)
	return t.took[min(len(t.took)*p/100, len(t.took)-1)]
}

func (r *results) setState(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state = s
}

func (r *results) problem(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.problems = append(r.problems, fmt.Sprintf(format, args...))
}

func (r *results) page(label string, d time.Duration, status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pages[label] == nil {
		r.pages[label] = &timing{}
	}
	r.pages[label].add(d, status, status == http.StatusOK)
}

type runner struct {
	opt    runOptions
	target target
	api    *http.Client
	res    *results
}

// run puts the D15 load on a server and prints what it measured. ok says
// whether every target that can be seen from here was met.
func run(ctx context.Context, t target, opt runOptions, out io.Writer) (ok bool, err error) {
	opt.url = strings.TrimSuffix(opt.url, "/")
	r := &runner{
		opt: opt, target: t,
		api: &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 64, MaxIdleConns: 64}},
		res: &results{state: steady, answered: time.Now(), events: map[string]*timing{steady: {}, burst: {}, drain: {}}, pages: map[string]*timing{}},
	}
	// Log everybody in first: it isn't part of the load.
	browsers := make([]*http.Client, opt.users+1)
	for i := range browsers {
		if browsers[i], err = r.login(ctx); err != nil {
			return false, err
		}
	}

	ctx, stop := context.WithTimeout(ctx, opt.duration)
	defer stop()
	var wg sync.WaitGroup
	for i := range opt.users {
		wg.Go(func() { r.browse(ctx, browsers[i], uint64(i)) }) //nolint:gosec // G115: small
	}
	for p := range opt.outgoing {
		for e := range environments {
			wg.Go(func() { r.sendOutgoing(ctx, p, e) })
		}
	}
	for p := range opt.requests {
		for server := range appServers {
			wg.Go(func() { r.sendRequests(ctx, p, server) })
		}
	}
	r.res.answered = time.Now()
	r.sendEvents(ctx, browsers[opt.users])
	stop() // also when the server is gone and sendEvents gave up
	wg.Wait()
	return r.res.report(out), nil
}

// sendEvents keeps to the schedule whatever the server does: a slow answer
// doesn't slow the next request down, as with real clients.
func (r *runner) sendEvents(ctx context.Context, probe *http.Client) {
	g := newGenerator(uint64(time.Now().UnixNano())) //nolint:gosec // G115: any seed will do
	var wg sync.WaitGroup
	defer wg.Wait()
	inFlight := make(chan struct{}, 512)
	started := time.Now()
	next, bursts, bursting := started, 0, false
	for ctx.Err() == nil {
		// The first burst starts a fifth into the first cycle, so that a
		// steady part comes before and after every one.
		into := (time.Since(started) + r.opt.burstEvery*4/5) % r.opt.burstEvery
		now := r.opt.burstRate > 0 && time.Since(started) >= r.opt.burstEvery/5 && into < r.opt.burstFor
		rate := r.opt.rate
		if now {
			rate = r.opt.burstRate
		}
		if now && !bursting {
			r.res.setState(burst)
		}
		if !now && bursting {
			bursts++
			r.res.setState(drain)
			marker := g.marker(fmt.Sprintf(`App\Exceptions\LoadMarker%d`, time.Now().UnixMilli()), time.Now())
			wg.Go(func() { r.timeBacklog(ctx, probe, marker) })
		}
		bursting = now

		next = next.Add(time.Second / time.Duration(rate))
		if d := time.Until(next); d > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(d):
			}
		} else if d < -time.Second {
			next = time.Now()
			r.res.problem("the load generator fell a second behind its schedule")
		}
		ev := g.event(time.Now())
		select {
		case inFlight <- struct{}{}:
		default:
			r.res.problem("more than %d requests were waiting for an answer", cap(inFlight))
			continue
		}
		r.res.mu.Lock()
		state, answered := r.res.state, r.res.answered
		r.res.mu.Unlock()
		if time.Since(answered) > giveUpAfter {
			<-inFlight
			r.res.problem("the server stopped answering, so the run ended early")
			return
		}
		wg.Go(func() {
			defer func() { <-inFlight }()
			status, took, code := r.send(ctx, ev)
			if status == 0 && ctx.Err() != nil {
				return // cut off by the end of the run
			}
			r.res.mu.Lock()
			defer r.res.mu.Unlock()
			r.res.events[state].add(took, status, status == http.StatusAccepted)
			if code == "queue_full" {
				r.res.events[state].queueFull++
			}
			if status != 0 {
				r.res.answered = time.Now()
			}
		})
	}
}

// send posts one event as the SDK does and returns the status, 0 for none,
// and the error code of a refusal.
func (r *runner) send(ctx context.Context, ev event) (int, time.Duration, string) {
	return r.post(ctx, endpoint(ev.kind), r.target.Projects[ev.project].Key, mustJSON(ev.body))
}

func (r *runner) post(ctx context.Context, path, key string, body []byte) (int, time.Duration, string) {
	var zipped bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&zipped, 6) // what the SDK uses
	_, _ = zw.Write(body)
	_ = zw.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.opt.url+path, &zipped)
	if err != nil {
		return 0, 0, ""
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	started := time.Now()
	resp, err := r.api.Do(req) //nolint:gosec // G704: the URL is the operator's own flag
	if err != nil {
		return 0, time.Since(started), ""
	}
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	took := time.Since(started)
	var refusal struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if resp.StatusCode >= 400 {
		_ = json.Unmarshal(reply, &refusal)
	}
	return resp.StatusCode, took, refusal.Error.Code
}

var issueLinkRe = regexp.MustCompile(`href="/issues/(\d+)"`)

// timeBacklog measures how long the events queued in a burst take to be
// stored. The queue is first in, first out, so once an event sent at the end
// of the burst is on the dashboard, everything before it is too.
func (r *runner) timeBacklog(ctx context.Context, probe *http.Client, marker event) {
	started := time.Now()
	for {
		status, _, _ := r.send(ctx, marker)
		if status == http.StatusAccepted {
			break
		}
		if !pause(ctx, 250*time.Millisecond) {
			return
		}
	}
	path := "/issues?type=" + url.QueryEscape(marker.body.Exception.Type)
	for {
		_, body, _ := r.get(ctx, probe, path)
		if issueLinkRe.MatchString(body) {
			break
		}
		if !pause(ctx, 500*time.Millisecond) {
			if time.Since(started) > backlogTarget {
				r.res.problem("the backlog after a burst wasn't cleared when the run ended")
			}
			return
		}
	}
	r.res.mu.Lock()
	defer r.res.mu.Unlock()
	r.res.backlogs = append(r.res.backlogs, time.Since(started))
	if r.res.state == drain {
		r.res.state = steady
	}
}

// sendOutgoing sends one app's outgoing calls once a minute. The last app has
// a host that is down, so it sends every 10 seconds, the soonest the SDK does.
func (r *runner) sendOutgoing(ctx context.Context, project, env int) {
	g := newGenerator(uint64(100 + project*10 + env)) //nolint:gosec // G115: small
	every := time.Minute
	if project == r.opt.outgoing-1 && env == 0 {
		every = 10 * time.Second
	}
	if !pause(ctx, time.Duration(g.rng.Int64N(int64(every)))) {
		return
	}
	for {
		b := g.outgoing(environments[env], time.Now(), r.opt.hosts, 50)
		status, took, _ := r.post(ctx, "/api/v1/telemetry", r.target.Projects[project].Key, mustJSON(b))
		if ctx.Err() != nil {
			return
		}
		r.res.mu.Lock()
		r.res.batches.add(took, status, status == http.StatusAccepted)
		r.res.mu.Unlock()
		if !pause(ctx, every) {
			return
		}
	}
}

// sendRequests sends one app server's requests once a minute: a batch after
// the other, as a queue worker or the SDK's own connection would.
func (r *runner) sendRequests(ctx context.Context, project, server int) {
	g := newGenerator(uint64(500 + project*10 + server)) //nolint:gosec // G115: small
	if !pause(ctx, time.Duration(g.rng.Int64N(int64(min(time.Minute, r.opt.duration/2))))) {
		return
	}
	for {
		for _, b := range g.requests(environments[0], time.Now(), r.opt.routes) {
			status, took, _ := r.post(ctx, "/api/v1/telemetry", r.target.Projects[project].Key, mustJSON(b))
			if ctx.Err() != nil {
				return
			}
			r.res.mu.Lock()
			r.res.requests.add(took, status, status == http.StatusAccepted)
			r.res.mu.Unlock()
		}
		if !pause(ctx, time.Minute) {
			return
		}
	}
}

// browse is one person going from page to page, reading each for a moment.
func (r *runner) browse(ctx context.Context, c *http.Client, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 3)) //nolint:gosec // G404: reproducible load, not a secret
	var issue string
	for pause(ctx, r.opt.think/2+time.Duration(rng.Int64N(int64(r.opt.think)+1))) {
		project := strconv.FormatInt(r.target.Projects[rng.IntN(projectCount)].ID, 10)
		pages := [][2]string{
			{"/", "/"},
			{"/issues", "/issues"},
			{"/issues?sort=count", "/issues?sort=count"},
			{"/issues?range=24h", "/issues?range=24h"},
			{"/issues?project=N", "/issues?project=" + project},
			{"/issues?q=S", "/issues?q=Handler" + strconv.Itoa(rng.IntN(fingerprintCount))},
			{"/queue-failures", "/queue-failures"},
			{"/queue-failures/jobs", "/queue-failures/jobs"},
		}
		if issue != "" {
			pages = append(pages, [2]string{"/issues/N", "/issues/" + issue}, [2]string{"/issues/N", "/issues/" + issue})
		}
		if r.opt.outgoing > 0 {
			host := "/outgoing/" + outgoingHost(rng.IntN(r.opt.hosts))
			busy := strconv.FormatInt(r.target.Projects[rng.IntN(r.opt.outgoing)].ID, 10)
			pages = append(pages,
				[2]string{"/outgoing", "/outgoing"},
				[2]string{"/outgoing?range=1h", "/outgoing?range=1h"},
				[2]string{"/outgoing?range=24h", "/outgoing?range=24h"},
				[2]string{"/outgoing?project=N", "/outgoing?project=" + busy},
				[2]string{"/outgoing?project=N&range=24h", "/outgoing?range=24h&project=" + busy},
				[2]string{"/outgoing/H", host},
				[2]string{"/outgoing/H?range=24h", host + "?range=24h"})
		}
		if r.opt.requests > 0 {
			busy := strconv.FormatInt(r.target.Projects[rng.IntN(r.opt.requests)].ID, 10)
			route := "/requests/route?method=GET&route=" + url.QueryEscape(requestRoute(rng.IntN(r.opt.routes)))
			pages = append(pages,
				[2]string{"/requests", "/requests"},
				[2]string{"/requests?range=1h", "/requests?range=1h"},
				[2]string{"/requests?range=24h", "/requests?range=24h"},
				[2]string{"/requests?project=N", "/requests?project=" + busy},
				[2]string{"/requests?q=S", "/requests?q=section" + strconv.Itoa(rng.IntN(r.opt.routes))},
				[2]string{"/requests/route", route})
		}
		p := pages[rng.IntN(len(pages))]
		status, body, took := r.get(ctx, c, p[1])
		if ctx.Err() != nil {
			return
		}
		r.res.page(p[0], took, status)
		if links := issueLinkRe.FindAllStringSubmatch(body, -1); len(links) > 0 {
			issue = links[rng.IntN(len(links))][1]
		}
	}
}

func (r *runner) get(ctx context.Context, c *http.Client, path string) (status int, body string, took time.Duration) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.opt.url+path, nil)
	if err != nil {
		return 0, "", 0
	}
	started := time.Now()
	resp, err := c.Do(req) //nolint:gosec // G704: the URL is the operator's own flag
	if err != nil {
		return 0, "", time.Since(started)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, "", time.Since(started)
	}
	return resp.StatusCode, string(b), time.Since(started)
}

var csrfRe = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

func (r *runner) login(ctx context.Context) (*http.Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	c := &http.Client{Jar: jar, Timeout: 60 * time.Second}
	_, page, _ := r.get(ctx, c, "/login")
	token := csrfRe.FindStringSubmatch(page)
	if token == nil {
		return nil, fmt.Errorf("no login form at %s/login", r.opt.url)
	}
	form := url.Values{"email": {r.target.Email}, "password": {r.target.Password}, "csrf_token": {token[1]}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.opt.url+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", r.opt.url)
	resp, err := c.Do(req) //nolint:gosec // G704: the URL is the operator's own flag
	if err != nil {
		return nil, fmt.Errorf("log in: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("log in: %w", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Log out") {
		return nil, errors.New("log in: the server refused the prepared user; is it running on the prepared database?")
	}
	return c, nil
}

func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func (r *results) report(out io.Writer) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format, args...) }
	ms := func(d time.Duration) string { return strconv.FormatFloat(float64(d.Microseconds())/1000, 'f', 1, 64) }
	row := func(label string, t *timing) {
		p("%-34s %7d %8s %8s %8s %7d %v\n", label, len(t.took), ms(t.quantile(50)), ms(t.quantile(95)), ms(t.quantile(100)), t.failed, t.status)
	}
	p("%-34s %7s %8s %8s %8s %7s %s\n", "", "count", "p50 ms", "p95 ms", "max ms", "failed", "statuses")
	all := &timing{status: map[int]int{}}
	for _, state := range []string{steady, burst, drain} {
		t := r.events[state]
		row("events, "+state, t)
		all.took, all.failed = append(all.took, t.took...), all.failed+t.failed
		for s, n := range t.status {
			all.status[s] += n
		}
	}
	row("events, all", all)
	if len(r.batches.took) > 0 {
		row("outgoing batches", &r.batches)
	}
	if len(r.requests.took) > 0 {
		row("request batches", &r.requests)
	}
	var labels []string
	pages := &timing{status: map[int]int{}}
	for label, t := range r.pages {
		labels = append(labels, label)
		pages.took, pages.failed = append(pages.took, t.took...), pages.failed+t.failed
		for s, n := range t.status {
			pages.status[s] += n
		}
	}
	slices.Sort(labels)
	for _, label := range labels {
		row(label, r.pages[label])
	}
	row("pages, all", pages)
	p("backlog cleared after each burst:")
	for _, d := range r.backlogs {
		p(" %s", d.Round(100*time.Millisecond))
	}
	p("\n\n")

	ok := true
	check := func(pass bool, format string, args ...any) {
		word := "PASS"
		if !pass {
			word, ok = "FAIL", false
		}
		p("%s  %s\n", word, fmt.Sprintf(format, args...))
	}
	busy := r.events[burst].failed + r.events[drain].failed
	full := r.events[burst].queueFull + r.events[drain].queueFull
	check(all.quantile(95) < ingestTarget, "event responses: p95 %s ms, target %s", ms(all.quantile(95)), ingestTarget)
	check(r.events[steady].failed == 0, "events refused at the steady rate: %d", r.events[steady].failed)
	check(busy == full, "events refused in or after bursts: %d, %d of them because the queue was full", busy, full)
	check(r.batches.failed == 0, "outgoing batches refused: %d", r.batches.failed)
	check(r.requests.failed == 0, "request batches refused: %d", r.requests.failed)
	if len(r.backlogs) > 0 {
		check(slices.Max(r.backlogs) < backlogTarget, "longest backlog after a burst: %s, target %s", slices.Max(r.backlogs).Round(100*time.Millisecond), backlogTarget)
	}
	for _, label := range labels {
		t := r.pages[label]
		if t.quantile(95) >= pageTarget || t.failed > 0 {
			check(false, "%s: p95 %s ms, target %s, %d failed", label, ms(t.quantile(95)), pageTarget, t.failed)
		}
	}
	check(pages.quantile(95) < pageTarget && pages.failed == 0, "pages together: p95 %s ms, target %s, %d failed", ms(pages.quantile(95)), pageTarget, pages.failed)
	for i, what := range r.problems {
		if i == 5 {
			check(false, "and %d more", len(r.problems)-i)
			break
		}
		check(false, "%s", what)
	}
	return ok
}
