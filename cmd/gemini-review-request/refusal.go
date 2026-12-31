package main

import (
	"encoding/json"
	"strings"
)

type refusal struct {
	message string
	quotas  []quota
}

type quota struct{ limit, value, region string }

func (r refusal) zeroQuota() (quota, bool) {
	for _, q := range r.quotas {
		if q.value == "0" {
			return q, true
		}
	}
	return quota{}, false
}

// parseRefusal reads which quotas refused a request and what they allow.
// Google leaves the number out of its message and puts it in the details, as
// ErrorInfo metadata for a project's quota or as a QuotaFailure violation for
// a model's. An answer it cannot read, such as a proxy's page, names no quota.
func parseRefusal(answer []byte) refusal {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Details []struct {
				Metadata struct {
					Limit  string          `json:"quota_limit"`
					Value  json.RawMessage `json:"quota_limit_value"`
					Region string          `json:"quota_location"`
				} `json:"metadata"`
				Violations []struct {
					Limit      string            `json:"quotaId"`
					Value      json.RawMessage   `json:"quotaValue"`
					Dimensions map[string]string `json:"quotaDimensions"`
				} `json:"violations"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(answer, &parsed); err != nil {
		return refusal{message: "an answer that isn't a Gemini API error"}
	}
	r := refusal{message: oneLine(parsed.Error.Message)}
	if r.message == "" {
		r.message = "no reason given"
	}
	for _, d := range parsed.Error.Details {
		r.add(d.Metadata.Limit, d.Metadata.Value, d.Metadata.Region)
		for _, v := range d.Violations {
			r.add(v.Limit, v.Value, v.Dimensions["location"])
		}
	}
	return r
}

func (r *refusal) add(limit string, value json.RawMessage, region string) {
	if limit == "" {
		return
	}
	r.quotas = append(r.quotas, quota{limit: oneLine(limit), value: or(plain(value), "an unknown number"), region: or(region, "unknown")})
}

func or(s, fallback string) string {
	if s = oneLine(s); s == "" {
		return fallback
	}
	return s
}

// plain returns a value that Google sends as a string or as a number.
func plain(raw json.RawMessage) string {
	if text := strings.Trim(string(raw), `"`); text != "null" {
		return text
	}
	return ""
}
