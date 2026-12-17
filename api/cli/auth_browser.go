package cli

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/oauth2"
)

func browserLogin(command *cobra.Command, endpoint, scope string) (string, error) {
	const clientID = "borq-cli"
	resource := endpoint + "/api/v1"
	if scope == "" {
		scope = "app:read cluster:read organization:read"
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("start Borq browser callback: %w", err)
	}
	defer listener.Close()
	redirect := "http://" + listener.Addr().String() + "/callback"
	state, verifier := oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	query := url.Values{
		"client_id": {clientID}, "redirect_uri": {redirect}, "resource": {resource},
		"response_type": {"code"}, "scope": {scope}, "state": {state},
		"code_challenge_method": {"S256"}, "code_challenge": {oauth2.S256ChallengeFromVerifier(verifier)},
	}
	page := endpoint + "/api/auth/oauth/authorize?" + query.Encode()

	result := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /callback", func(writer http.ResponseWriter, request *http.Request) {
		values, err := url.ParseQuery(request.URL.RawQuery)
		code := values.Get("code")
		if err != nil || request.Host != listener.Addr().String() ||
			len(values["state"]) != 1 || len(values["iss"]) != 1 || len(values["code"]) > 1 || len(values["error"]) > 1 ||
			subtle.ConstantTimeCompare([]byte(values.Get("state")), []byte(state)) != 1 || values.Get("iss") != endpoint ||
			(code == "") == (values.Get("error") == "") {
			http.Error(writer, "Invalid Borq login response.", http.StatusBadRequest)
			return
		}
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("Referrer-Policy", "no-referrer")
		_, _ = fmt.Fprintln(writer, "Return to the Borq CLI to see the sign-in result.")
		select {
		case result <- code:
		default:
		}
	})
	server := http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}()
	serverError := make(chan error, 1)
	go func() { serverError <- server.Serve(listener) }()

	_, _ = fmt.Fprintf(command.ErrOrStderr(), "Open this URL to sign in to Borq:\n%s\n", page)
	openLoginBrowser(page)
	ctx, cancel := context.WithTimeout(command.Context(), 10*time.Minute)
	defer cancel()
	var code string
	select {
	case code = <-result:
	case err := <-serverError:
		return "", fmt.Errorf("serve Borq browser callback: %w", err)
	case <-ctx.Done():
		return "", fmt.Errorf("wait for Borq browser sign-in: %w", ctx.Err())
	}
	if code == "" {
		return "", errors.New("Borq browser sign-in was denied")
	}
	values := url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code},
		"code_verifier": {verifier}, "redirect_uri": {redirect}, "resource": {resource}}
	var response struct {
		AccessToken string `json:"access_token"`
	}
	if err := exchangeLogin(ctx, endpoint+"/api/auth/oauth/token", "application/x-www-form-urlencoded", strings.NewReader(values.Encode()), &response); err != nil {
		return "", err
	}
	return validateLoginToken(response.AccessToken)
}

func openLoginBrowser(address string) {
	var name string
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "linux":
		name = "xdg-open"
	default:
		return
	}
	process := exec.Command(name, address)
	if process.Start() == nil {
		go func() { _ = process.Wait() }()
	}
}
