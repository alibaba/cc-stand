package dingconfig

import (
	"encoding/json"
	"testing"
)

func TestCCScriptCloneAndDefaults(t *testing.T) {
	when := CCWhen{Script: &CCScript{Language: "sh", Code: "exit 1"}}
	cloned := when.Clone()
	cloned.Script.Code = "changed"
	if when.IsZero() || when.Script.Code != "exit 1" {
		t.Fatal("script missing or shared after clone")
	}
	if err := validateDefaultSubscriptionRule("group", DefaultSubscriptionRule{When: when}); err == nil {
		t.Fatal("script accepted as default message rule")
	}
}

func TestCCScheduleCloneAndDefaults(t *testing.T) {
	when := CCWhen{Schedule: &CCSchedule{CronExpr: "0 18 * * *"}}
	cloned := when.Clone()
	cloned.Schedule.CronExpr = "0 12 * * *"
	if when.IsZero() || when.Schedule.CronExpr != "0 18 * * *" {
		t.Fatal("schedule missing or shared after clone")
	}
	if err := validateDefaultSubscriptionRule("group", DefaultSubscriptionRule{When: when}); err == nil {
		t.Fatal("timer accepted as a default message rule")
	}
	if err := json.Unmarshal([]byte(`{"schedule":{"cron_expr":"0 12 * * *","interval":"30s"}}`), &cloned); err == nil {
		t.Fatal("unsupported schedule option silently ignored")
	}
}
