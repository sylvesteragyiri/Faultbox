package store

import (
	"context"
	"time"
)

// What host alerts need from storage (notify/outgoing.go): one period's
// totals, and which hosts each channel was already told about.

// OutgoingRule is what a host alert checks.
type OutgoingRule string

// The two rules.
const (
	OutgoingRuleFailures OutgoingRule = "failures" // the share of failed calls
	OutgoingRuleSlow     OutgoingRule = "slow"     // the p95 duration
)

// OutgoingPeriodStat is one host's calls from one project and environment in
// one period.
type OutgoingPeriodStat struct {
	OutgoingTotals
	ProjectID   int64
	Environment string
	Host        string
}

// OverFailureRate reports whether at least percent of the calls failed.
func (t OutgoingTotals) OverFailureRate(percent int) bool {
	return t.Calls > 0 && t.Failures()*100 >= t.Calls*int64(percent)
}

// OverP95 reports whether the p95 duration is longer than ms: whether more
// than 5% of the calls took longer. It's exact when ms is a bucket bound.
func (t OutgoingTotals) OverP95(ms int64) bool {
	var slower int64
	for i := jobBucket(ms) + 1; i < len(t.D); i++ {
		slower += t.D[i]
	}
	return slower*100 > t.Calls*5
}

// OutgoingPeriodStats returns every host with at least minCalls calls in the
// period starting at start. OutgoingOtherHost is left out: it mixes hosts,
// so it can't say which one is failing.
func (s *Store) OutgoingPeriodStats(ctx context.Context, start time.Time, minCalls int) ([]OutgoingPeriodStat, error) {
	// The primary key has one row per host, so there is nothing to add up;
	// the grouping only lets OutgoingTotals be read the same way everywhere.
	rows, err := s.reader.QueryContext(ctx, `SELECT project_id, environment, host, `+outgoingTotalsSelect+` FROM app_outgoing_counts
		WHERE period = ? AND host != ? AND calls >= ? GROUP BY project_id, environment, host`, //nolint:gosec // G202: built from constants
		start.UnixMilli(), OutgoingOtherHost, minCalls)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OutgoingPeriodStat
	for rows.Next() {
		var p OutgoingPeriodStat
		if err := rows.Scan(append([]any{&p.ProjectID, &p.Environment, &p.Host}, p.dest()...)...); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// OutgoingAlertKey identifies what a channel was alerted about.
type OutgoingAlertKey struct {
	ChannelID   int64
	ProjectID   int64
	Environment string
	Host        string
	Rule        OutgoingRule
}

// OutgoingAlert is the state of one alert.
type OutgoingAlert struct {
	OutgoingAlertKey
	Active    bool      // the host hasn't recovered since the alert
	AlertedAt time.Time // when it was sent
	OverAt    time.Time // the last time the host was over the limit
}

// OutgoingAlerts returns every stored alert state.
func (s *Store) OutgoingAlerts(ctx context.Context) ([]OutgoingAlert, error) {
	rows, err := s.reader.QueryContext(ctx,
		`SELECT channel_id, project_id, environment, host, rule, active, alerted_at, over_at FROM outgoing_alerts`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OutgoingAlert
	for rows.Next() {
		var (
			a             OutgoingAlert
			alerted, over int64
		)
		if err := rows.Scan(&a.ChannelID, &a.ProjectID, &a.Environment, &a.Host, &a.Rule, &a.Active, &alerted, &over); err != nil {
			return nil, err
		}
		a.AlertedAt, a.OverAt = fromMs(alerted), fromMs(over)
		out = append(out, a)
	}
	return out, rows.Err()
}

// SaveOutgoingAlert stores an alert's state.
func (s *Store) SaveOutgoingAlert(ctx context.Context, a OutgoingAlert) error {
	_, err := s.writer.ExecContext(ctx,
		`INSERT INTO outgoing_alerts (channel_id, project_id, environment, host, rule, active, alerted_at, over_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (channel_id, project_id, environment, host, rule)
		 DO UPDATE SET active = excluded.active, alerted_at = excluded.alerted_at, over_at = excluded.over_at`,
		a.ChannelID, a.ProjectID, a.Environment, a.Host, a.Rule, a.Active, a.AlertedAt.UnixMilli(), a.OverAt.UnixMilli())
	return err
}

// DeleteOutgoingAlert forgets an alert.
func (s *Store) DeleteOutgoingAlert(ctx context.Context, k OutgoingAlertKey) error {
	_, err := s.writer.ExecContext(ctx,
		`DELETE FROM outgoing_alerts WHERE channel_id = ? AND project_id = ? AND environment = ? AND host = ? AND rule = ?`,
		k.ChannelID, k.ProjectID, k.Environment, k.Host, k.Rule)
	return err
}
