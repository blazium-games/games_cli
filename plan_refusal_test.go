package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestPlanRefusalNamesThePlatformAndWhatToDo(t *testing.T) {
	err := &apiError{Status: http.StatusPaymentRequired, Code: 4068, Message: "Publishing to CrazyGames requires the Grow plan"}
	got := err.Error()
	for _, want := range []string{"Publishing to CrazyGames requires the Grow plan", "Plan page", "remove"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not mention %q", got, want)
		}
	}
	if err.retryable() || exitCode(err) != exitAPI {
		t.Error("a plan refusal must stop the upload with the API exit code")
	}
}
