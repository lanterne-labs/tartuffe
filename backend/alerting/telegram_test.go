package alerting

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

const testBotToken = "123456:SECRET-bot-token"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// assertNoToken checks the message of the error and every error of its chain:
// a caller that unwraps to *url.Error would log the token again.
func assertNoToken(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, secret := range []string{"SECRET", "the+message"} {
		if s := fmt.Sprintf("%+v", err); strings.Contains(s, secret) {
			t.Fatalf("%q is in the error: %s", secret, s)
		}
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		t.Fatalf("the URL is still reachable in the chain: %s", urlErr.URL)
	}
}

func TestSendNetworkErrorHidesToken(t *testing.T) {
	refused := errors.New("dial tcp: connection refused")
	for _, cause := range []error{refused, context.Canceled, context.DeadlineExceeded} {
		n := &TelegramNotifier{
			botToken: testBotToken,
			chatID:   "42",
			httpClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if !strings.Contains(r.URL.Path, testBotToken) {
					t.Errorf("the request lost the token: %s", r.URL.Path)
				}
				return nil, cause
			})},
		}
		err := n.Send(context.Background(), "the message")
		assertNoToken(t, err)
		if !errors.Is(err, cause) {
			t.Fatalf("the cause %v is lost: %v", cause, err)
		}
	}
}

func TestSendInvalidURLHidesToken(t *testing.T) {
	n := &TelegramNotifier{botToken: testBotToken + "\n", chatID: "42", httpClient: http.DefaultClient}
	assertNoToken(t, n.Send(context.Background(), "the message"))
}
