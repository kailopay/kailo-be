package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/febry3/kailopay-be/internal/usecase"
)

type callbackServiceFake struct {
	token string
	raw   []byte
	err   error
}

func (s *callbackServiceFake) Process(_ context.Context, raw []byte, token string) error {
	s.raw, s.token = raw, token
	return s.err
}

func TestXenditCallbackHandlerPassesExactBodyAndToken(t *testing.T) {
	service := &callbackServiceFake{}
	handler := NewXenditCallbackHandler(service, nil)
	router := http.NewServeMux()
	router.HandleFunc("POST /callbacks/payments/xendit", func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	})
	request := httptest.NewRequest(http.MethodPost, "/callbacks/payments/xendit", strings.NewReader(`{"event":"payment.capture"}`))
	request.Header.Set("x-callback-token", "secret-token")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK || service.token != "secret-token" || string(service.raw) != `{"event":"payment.capture"}` {
		t.Fatalf("status = %d, token/raw = %q/%q", response.Code, service.token, service.raw)
	}
}

func TestXenditCallbackHandlerMapsAuthAndMalformedErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
	}{
		{name: "auth", err: usecase.ErrInvalidCallback, status: http.StatusUnauthorized},
		{name: "malformed", err: usecase.ErrUnsupportedCallback, status: http.StatusBadRequest},
		{name: "missing checkout retry", err: usecase.ErrOrderNotFound, status: http.StatusServiceUnavailable},
		{name: "mismatch retained", err: usecase.ErrPaymentMismatch, status: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service := &callbackServiceFake{err: tc.err}
			handler := NewXenditCallbackHandler(service, nil)
			request := httptest.NewRequest(http.MethodPost, "/callbacks/payments/xendit", strings.NewReader(`{}`))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d", response.Code, tc.status)
			}
		})
	}
}
