package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/stefanmcshane/borq/foundations/oidc"
)

type workloadLoginOptions struct {
	name, assertion, assertionFile string
	credentials                    oidc.ClientCredentials
}

func addWorkloadLoginFlags(command *cobra.Command, options *workloadLoginOptions) {
	flags := command.Flags()
	flags.StringVar(&options.name, "workload", "", "Server workload rule name (BORQ_WORKLOAD).")
	flags.StringVar(&options.assertion, "oidc-token", "", "Signed workload assertion (BORQ_OIDC_TOKEN).")
	flags.StringVar(&options.assertionFile, "oidc-token-file", "", "Private file with a signed workload assertion (BORQ_OIDC_TOKEN_FILE).")
	flags.StringVar(&options.credentials.Issuer, "oidc-issuer", "", "OIDC issuer for client credentials (BORQ_OIDC_ISSUER).")
	flags.StringVar(&options.credentials.ClientID, "oidc-client-id", "", "OIDC client ID (BORQ_OIDC_CLIENT_ID).")
	flags.StringVar(&options.credentials.ClientSecret, "oidc-client-secret", "", "OIDC client secret (BORQ_OIDC_CLIENT_SECRET).")
	flags.StringVar(&options.credentials.Scope, "oidc-scope", "", "Scopes to request from the issuer (BORQ_OIDC_SCOPE).")
	flags.StringVar(&options.credentials.Resource, "oidc-resource", "", "OAuth resource to request from the issuer (BORQ_OIDC_RESOURCE).")
	flags.StringVar(&options.credentials.Audience, "oidc-audience", "", "Audience to request from issuers that accept this parameter (BORQ_OIDC_AUDIENCE).")
}

func loginEnvironment(command *cobra.Command, options loginOptions) (loginOptions, error) {
	setting := func(flag, variable, value string) string {
		if !command.Flags().Changed(flag) {
			return os.Getenv(variable)
		}
		return value
	}
	options.server = setting("api-url", "BORQ_API_URL", options.server)
	options.tokenFile = setting("token-file", "BORQ_TOKEN_FILE", options.tokenFile)
	options.browserScope = setting("scope", "BORQ_LOGIN_SCOPE", options.browserScope)
	if value := setting("browser", "BORQ_LOGIN_BROWSER", ""); value != "" {
		browser, err := strconv.ParseBool(value)
		if err != nil {
			return loginOptions{}, errors.New("BORQ_LOGIN_BROWSER must be true or false")
		}
		options.browser = browser
	}
	options.workload.name = setting("workload", "BORQ_WORKLOAD", options.workload.name)
	options.workload.assertion = setting("oidc-token", "BORQ_OIDC_TOKEN", options.workload.assertion)
	options.workload.assertionFile = setting("oidc-token-file", "BORQ_OIDC_TOKEN_FILE", options.workload.assertionFile)
	credentials := options.workload.credentials
	credentials.Issuer = setting("oidc-issuer", "BORQ_OIDC_ISSUER", credentials.Issuer)
	credentials.ClientID = setting("oidc-client-id", "BORQ_OIDC_CLIENT_ID", credentials.ClientID)
	credentials.ClientSecret = setting("oidc-client-secret", "BORQ_OIDC_CLIENT_SECRET", credentials.ClientSecret)
	credentials.Scope = setting("oidc-scope", "BORQ_OIDC_SCOPE", credentials.Scope)
	credentials.Resource = setting("oidc-resource", "BORQ_OIDC_RESOURCE", credentials.Resource)
	credentials.Audience = setting("oidc-audience", "BORQ_OIDC_AUDIENCE", credentials.Audience)
	options.workload.credentials = credentials
	return options, nil
}

func (options workloadLoginOptions) configured() bool {
	return options != (workloadLoginOptions{})
}

func workloadLogin(ctx context.Context, endpoint string, options workloadLoginOptions) (string, error) {
	if strings.TrimSpace(options.name) == "" {
		return "", errors.New("provide --workload or BORQ_WORKLOAD")
	}
	assertion := options.assertion
	credentials := options.credentials
	switch {
	case options.assertion != "" || options.assertionFile != "":
		if options.assertion != "" && options.assertionFile != "" || credentials != (oidc.ClientCredentials{}) {
			return "", errors.New("provide one OIDC token source or OIDC client credentials")
		}
		if options.assertionFile != "" {
			data, err := readPrivateTokenData(options.assertionFile, 16<<10)
			if err != nil {
				return "", err
			}
			assertion = string(data)
		}
	default:
		if credentials.Issuer == "" || credentials.ClientID == "" || credentials.ClientSecret == "" {
			return "", errors.New("provide an OIDC token or the OIDC issuer, client ID, and client secret")
		}
		var err error
		assertion, err = credentials.WorkloadAssertion(ctx)
		if err != nil {
			return "", err
		}
	}
	assertion = strings.TrimSpace(assertion)
	if len(assertion) > 16<<10 || strings.Count(assertion, ".") != 2 || strings.ContainsAny(assertion, " \t\r\n") {
		return "", errors.New("the OIDC workload assertion must be a signed JWT")
	}
	input, err := json.Marshal(struct {
		Workload  string `json:"workload"`
		Assertion string `json:"assertion"`
	}{options.name, assertion})
	if err != nil {
		return "", err
	}
	var result struct {
		Token string `json:"token"`
	}
	if err := exchangeLogin(ctx, endpoint+"/api/auth/workload/token", "application/json", bytes.NewReader(input), &result); err != nil {
		return "", err
	}
	return validateLoginToken(result.Token)
}

// exchangeLogin decodes into the caller's response pointer and keeps provider errors out of CLI logs.
func exchangeLogin(ctx context.Context, endpoint, contentType string, body io.Reader, result any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", contentType)
	client := http.Client{Timeout: 30 * time.Second, CheckRedirect: refuseAuthenticationRedirect}
	response, err := client.Do(request)
	if err != nil {
		return errors.New("cannot contact Borq to exchange login credentials")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New("Borq rejected the login exchange (HTTP " + strconv.Itoa(response.StatusCode) + ")")
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(result); err != nil {
		return errors.New("Borq returned an invalid login response")
	}
	return nil
}
