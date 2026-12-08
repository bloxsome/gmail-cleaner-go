package models

import (
	"testing"
)

func TestFilters_NormalizeAndValidate_NilAndEmpty(t *testing.T) {
	var nilFilters *Filters
	if err := nilFilters.NormalizeAndValidate(); err != nil {
		t.Fatalf("expected nil Filters to validate without error, got %v", err)
	}

	empty := ""
	spaces := "   "
	f := &Filters{
		OlderThan:  &empty,
		AfterDate:  &empty,
		BeforeDate: &empty,
		LargerThan: &empty,
		Category:   &empty,
		Sender:     &spaces,
		Label:      &empty,
	}
	if err := f.NormalizeAndValidate(); err != nil {
		t.Fatalf("expected empty strings to normalize cleanly, got %v", err)
	}
	if f.OlderThan != nil || f.AfterDate != nil || f.BeforeDate != nil ||
		f.LargerThan != nil || f.Category != nil || f.Sender != nil || f.Label != nil {
		t.Fatalf("expected all empty fields to be coerced to nil, got %+v", f)
	}
}

func TestFilters_NormalizeAndValidate_ValidInputs(t *testing.T) {
	f := &Filters{
		OlderThan:  StrPtr("30d"),
		AfterDate:  StrPtr("2024/01/15"),
		BeforeDate: StrPtr("2024/12/31"),
		LargerThan: StrPtr("5m"),
		Category:   StrPtr("PROMOTIONS"),
		Sender:     StrPtr("  news@example.com  "),
		Label:      StrPtr("Label_1"),
	}
	if err := f.NormalizeAndValidate(); err != nil {
		t.Fatalf("expected valid filters to pass, got %v", err)
	}
	if f.Category == nil || *f.Category != "promotions" {
		t.Fatalf("expected category lowercased to promotions, got %v", f.Category)
	}
	if f.Sender == nil || *f.Sender != "news@example.com" {
		t.Fatalf("expected trimmed sender, got %v", f.Sender)
	}

	// Domain-only sender should also be accepted.
	domainFilter := &Filters{Sender: StrPtr("example.com")}
	if err := domainFilter.NormalizeAndValidate(); err != nil {
		t.Fatalf("expected domain sender to pass, got %v", err)
	}
}

func TestFilters_NormalizeAndValidate_InvalidInputs(t *testing.T) {
	cases := []struct {
		name    string
		filters Filters
	}{
		{"invalid older_than", Filters{OlderThan: StrPtr("30m")}},
		{"invalid after_date", Filters{AfterDate: StrPtr("2024-01-15")}},
		{"invalid before_date", Filters{BeforeDate: StrPtr("01/15/2024")}},
		{"invalid larger_than", Filters{LargerThan: StrPtr("10TB")}},
		{"invalid category", Filters{Category: StrPtr("spam")}},
		{"invalid sender without @ or .", Filters{Sender: StrPtr("notanemail")}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.filters
			if err := f.NormalizeAndValidate(); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}
