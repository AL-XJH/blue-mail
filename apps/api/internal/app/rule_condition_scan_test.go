package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

type ruleConditionScanRow struct {
	values [14]string
}

func newRuleConditionScanRow(conditions, from, subject string) *ruleConditionScanRow {
	return &ruleConditionScanRow{values: [14]string{
		"rule", "user", "mailbox", "Example", "all", conditions, `[{"type":"star"}]`,
		from, subject, "star", "", "", "", "2027-01-02T00:00:00Z",
	}}
}

func (r *ruleConditionScanRow) Scan(dest ...any) error {
	if len(dest) != len(r.values) {
		return fmt.Errorf("unexpected scan width %d", len(dest))
	}
	for i, dest := range dest {
		switch dest := dest.(type) {
		case *string:
			*dest = r.values[i]
		case *int:
			*dest = 1
		default:
			return fmt.Errorf("unexpected scan destination %T", dest)
		}
	}
	return nil
}

func TestScanRuleConditionNormalization(t *testing.T) {
	leaf := MailRuleCondition{Field: "subject", Operator: "contains", Value: "report"}
	all := MailRuleCondition{Field: "all", Operator: "equals", Value: "true"}
	for _, tc := range []struct {
		name, stored, from, subject string
		want                        []MailRuleCondition
	}{
		{"flat", `[{"field":" Subject ","operator":" CONTAINS ","value":" report "},{"field":"all"}]`, "", "", []MailRuleCondition{leaf, all}},
		{"nested", `[{"matchMode":" OR ","conditions":[{"field":"subject","value":"report"},{"field":"all"}]}]`, "", "", []MailRuleCondition{{MatchMode: "any", Conditions: []MailRuleCondition{leaf, all}}}},
		{"legacy", `[]`, " person@example.test ", " report ", []MailRuleCondition{{Field: "from", Operator: "contains", Value: "person@example.test"}, leaf}},
		{"explicit overrides legacy", `[{"field":"all"}]`, "ignored@example.test", "ignored", []MailRuleCondition{all}},
		{"no conditions", `[]`, "", "", nil},
		{"null list", `null`, "", "", nil},
		{"partial JSON", `[{"field":"all"},{"field":"subject","value":42}]`, "", "", nil},
		{"invalid leaf", `[{"field":"all"},{"field":"unknown","value":"x"}]`, "", "", nil},
		{"invalid nested leaf", `[{"conditions":[{"field":"all"},{"field":"subject"}]}]`, "", "", nil},
		{"invalid group", `[{"field":"subject","conditions":[{"field":"all"}]}]`, "", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := newRuleConditionScanRow(tc.stored, tc.from, tc.subject)
			for range 2 {
				got, err := scanRule(row)
				if tc.want == nil {
					if !errors.Is(err, errInvalidStoredRule) || got.Enabled || len(got.Conditions) != 0 || len(got.Actions) != 0 {
						t.Fatalf("invalid stored plan: rule=%+v err=%v", got, err)
					}
					continue
				}
				if err != nil || !got.Enabled || !reflect.DeepEqual(got.Conditions, tc.want) {
					t.Fatalf("conditions=%+v err=%v; want %+v", got.Conditions, err, tc.want)
				}
				got.Conditions[0].Value = "changed after scan"
				if len(got.Conditions[0].Conditions) > 0 {
					got.Conditions[0].Conditions[0].Value = "changed child"
				}
			}
		})
	}
}

func TestNormalizeRuleConditionsRetainsCallerValues(t *testing.T) {
	const stored = `[{"field":" Subject ","value":" report "},{"field":"unknown","value":"drop"},{"matchMode":"OR","conditions":[{"field":"all"},{"field":"unknown","value":"drop child"}]}]`
	var items, original []MailRuleCondition
	if err := json.Unmarshal([]byte(stored), &items); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(stored), &original); err != nil {
		t.Fatal(err)
	}
	got, dropped := normalizeRuleConditionsCount(items, "", "")
	if dropped != 2 || len(got) != 2 || len(got[1].Conditions) != 1 {
		t.Fatalf("normalization=%+v dropped=%d", got, dropped)
	}
	if !reflect.DeepEqual(items, original) {
		t.Fatal("normalization changed caller input")
	}
	got[0].Value = "changed"
	got[1].Conditions[0].Value = "changed child"
	if !reflect.DeepEqual(items, original) {
		t.Fatal("normalized conditions share storage with caller")
	}
}

func BenchmarkScanRuleConditions(b *testing.B) {
	for _, count := range []int{1, 5, 20, 100} {
		conditions := make([]MailRuleCondition, count)
		for i := range conditions {
			conditions[i] = MailRuleCondition{Field: " Subject ", Operator: " CONTAINS ", Value: " report "}
		}
		encoded, err := json.Marshal(conditions)
		if err != nil {
			b.Fatal(err)
		}
		row := newRuleConditionScanRow(string(encoded), "", "")
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := scanRule(row); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
