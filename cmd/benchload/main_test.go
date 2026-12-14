package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStreamSuccessRequiresCompleteOrderedEvents(t *testing.T) {
	content := "data: {\"choices\":[{\"delta\":{\"content\":\"x\"},\"finish_reason\":null}]}\n\n"
	finish := "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
	done := "data: [DONE]\n\n"
	for _, tc := range []struct {
		body  string
		valid bool
	}{
		{content + finish + done, true}, {content + done, false}, {content + finish, false},
		{content + finish + done + done, false}, {content + finish + done + "data: {}\n\n", false},
		{content + finish + content + done, false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, tc.body)
		}))
		got := execute(s.Client(), s.URL, "{}", "", false)
		s.Close()
		if got.valid != tc.valid {
			t.Errorf("got %v want %v for %q", got.valid, tc.valid, tc.body)
		}
	}
}
