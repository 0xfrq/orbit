package deployments

import (
	"strings"
	"testing"
)

func TestStatusValidityAndSettled(t *testing.T) {
	all := []Status{StatusQueued, StatusFetchingSource, StatusBuilding, StatusPushingImage, StatusDeploying,
		StatusWaitingForReadiness, StatusRunning, StatusFailed, StatusCancelling, StatusCancelled, StatusRollingBack, StatusRolledBack}
	for _, s := range all {
		if !s.Valid() {
			t.Errorf("%s should be valid", s)
		}
	}
	if Status("BOGUS").Valid() {
		t.Error("unknown status must be invalid")
	}
	settled := map[Status]bool{StatusRunning: true, StatusFailed: true, StatusCancelled: true, StatusRolledBack: true}
	for _, s := range all {
		if s.Settled() != settled[s] {
			t.Errorf("Settled(%s)=%v want %v", s, s.Settled(), settled[s])
		}
	}
}

func TestTransitionAllowList(t *testing.T) {
	allowed := []struct{ from, to Status }{
		{StatusQueued, StatusFetchingSource},
		{StatusQueued, StatusRollingBack},
		{StatusQueued, StatusDeploying},
		{StatusFetchingSource, StatusBuilding},
		{StatusBuilding, StatusPushingImage},
		{StatusPushingImage, StatusDeploying},
		{StatusDeploying, StatusWaitingForReadiness},
		{StatusRollingBack, StatusWaitingForReadiness},
		{StatusWaitingForReadiness, StatusRunning},
		{StatusFetchingSource, StatusFailed},
		{StatusBuilding, StatusCancelling},
		{StatusWaitingForReadiness, StatusCancelling},
		{StatusCancelling, StatusCancelled},
		{StatusCancelling, StatusFailed},
		{StatusRunning, StatusRolledBack},
	}
	for _, tc := range allowed {
		if !CanTransition(tc.from, tc.to) {
			t.Errorf("%s -> %s should be allowed", tc.from, tc.to)
		}
		if err := CheckTransition(tc.from, tc.to); err != nil {
			t.Errorf("CheckTransition(%s,%s): %v", tc.from, tc.to, err)
		}
	}
	denied := []struct{ from, to Status }{
		{StatusQueued, StatusRunning},
		{StatusQueued, StatusBuilding},
		{StatusRunning, StatusCancelling},
		{StatusRunning, StatusFailed},
		{StatusRunning, StatusRollingBack},
		{StatusFailed, StatusQueued},
		{StatusCancelled, StatusQueued},
		{StatusRolledBack, StatusRunning},
		{StatusFailed, StatusRunning},
		{StatusCancelled, StatusFailed},
		{StatusWaitingForReadiness, StatusDeploying},
		{StatusCancelling, StatusRunning},
		{Status("UNKNOWN"), StatusQueued},
		{StatusQueued, Status("UNKNOWN")},
	}
	for _, tc := range denied {
		if CanTransition(tc.from, tc.to) {
			t.Errorf("%s -> %s must be denied", tc.from, tc.to)
		}
		err := CheckTransition(tc.from, tc.to)
		if err == nil || !strings.Contains(err.Error(), "illegal deployment transition") {
			t.Errorf("CheckTransition(%s,%s) = %v", tc.from, tc.to, err)
		}
	}
}

func TestExpectedInitialStage(t *testing.T) {
	cases := map[string]Status{
		"deploy":   StatusFetchingSource,
		"rollback": StatusRollingBack,
		"restart":  StatusDeploying,
		"":         StatusFetchingSource,
	}
	for kind, want := range cases {
		if got := ExpectedInitialStage(kind); got != want {
			t.Errorf("ExpectedInitialStage(%q)=%s want %s", kind, got, want)
		}
	}
}
