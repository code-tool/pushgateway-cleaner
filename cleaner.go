package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type cleaner struct {
	baseURL    *url.URL
	username   string
	password   string
	expiration time.Duration
	dryRun     bool
	client     *http.Client
	now        func() time.Time
	log        *slog.Logger
}

type group struct {
	labels   map[string]string
	lastPush time.Time
}

// clean deletes all expired groups. A failed deletion does not stop the
// others; all failures are returned joined.
func (c *cleaner) clean(ctx context.Context) error {
	groups, err := c.fetchGroups(ctx)
	// Unreadable groups are reported, but must not block cleaning the rest.
	errs := []error{err}

	cutoff := c.now().Add(-c.expiration)
	var expired, deleted int
	for _, g := range groups {
		if !g.lastPush.Before(cutoff) {
			continue
		}
		expired++
		log := c.log.With("labels", g.labels, "last_push", g.lastPush.UTC().Format(time.RFC3339))
		if c.dryRun {
			log.Info("would delete group (dry run)")
			continue
		}
		if err := c.deleteGroup(ctx, g.labels); err != nil {
			errs = append(errs, fmt.Errorf("delete group %v: %w", g.labels, err))
			if ctx.Err() != nil {
				break
			}
			continue
		}
		deleted++
		log.Info("deleted group")
	}
	c.log.Info("done", "groups", len(groups), "expired", expired, "deleted", deleted, "dry_run", c.dryRun)
	return errors.Join(errs...)
}

// fetchGroups lists groups through the JSON API. It may return both the
// readable groups and an error describing the unreadable ones.
func (c *cleaner) fetchGroups(ctx context.Context) ([]group, error) {
	resp, err := c.do(ctx, http.MethodGet, "/api/v1/metrics")
	if err != nil {
		return nil, fmt.Errorf("list groups: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list groups: %w", statusError(resp))
	}

	var body struct {
		Status string `json:"status"`
		Data   []struct {
			Labels   map[string]string `json:"labels"`
			PushTime struct {
				Metrics []struct {
					Value string `json:"value"`
				} `json:"metrics"`
			} `json:"push_time_seconds"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("list groups: decode response: %w", err)
	}
	if body.Status != "success" {
		return nil, fmt.Errorf("list groups: unexpected API status %q", body.Status)
	}

	var groups []group
	var errs []error
	for _, d := range body.Data {
		if d.Labels["job"] == "" || len(d.PushTime.Metrics) != 1 {
			errs = append(errs, fmt.Errorf("group %v: missing job or push_time_seconds", d.Labels))
			continue
		}
		seconds, err := strconv.ParseFloat(d.PushTime.Metrics[0].Value, 64)
		// The range check also rejects NaN and infinities.
		if err != nil || !(seconds >= 0 && seconds < 1e12) {
			errs = append(errs, fmt.Errorf("group %v: bad push_time_seconds %q", d.Labels, d.PushTime.Metrics[0].Value))
			continue
		}
		groups = append(groups, group{labels: d.Labels, lastPush: time.UnixMilli(int64(seconds * 1000))})
	}
	return groups, errors.Join(errs...)
}

func (c *cleaner) deleteGroup(ctx context.Context, labels map[string]string) error {
	resp, err := c.do(ctx, http.MethodDelete, groupPath(labels))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// Only 202 counts: a redirect followed as GET could end in a 200.
	if resp.StatusCode != http.StatusAccepted {
		return statusError(resp)
	}
	return nil
}

func (c *cleaner) do(ctx context.Context, method, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL.String()+path, nil)
	if err != nil {
		return nil, err
	}
	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	return c.client.Do(req)
}

func statusError(resp *http.Response) error {
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return fmt.Errorf("unexpected status %s: %s", resp.Status, strings.TrimSpace(string(msg)))
}

func groupPath(labels map[string]string) string {
	var b strings.Builder
	b.WriteString("/metrics/job@base64/" + encodeValue(labels["job"]))
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		if name != "job" {
			b.WriteString("/" + url.PathEscape(name) + "@base64/" + encodeValue(labels[name]))
		}
	}
	return b.String()
}

func encodeValue(v string) string {
	if v == "" {
		return "=" // Pushgateway's notation for an empty value.
	}
	return base64.RawURLEncoding.EncodeToString([]byte(v))
}
