package official

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestFetchOpenCodeLatestTag(t *testing.T) {
	orig := defaultOpenCodeHTTPClient
	t.Cleanup(func() { defaultOpenCodeHTTPClient = orig })

	tests := []struct {
		name    string
		status  int
		loc     string
		wantTag string
		wantErr bool
	}{
		{
			name:    "redirect to release tag",
			status:  http.StatusFound,
			loc:     "https://github.com/anomalyco/opencode/releases/tag/v1.2.3",
			wantTag: "v1.2.3",
		},
		{
			name:    "redirect with unexpected path",
			status:  http.StatusFound,
			loc:     "https://github.com/anomalyco/opencode/releases",
			wantErr: true,
		},
		{
			name:    "redirect missing location header",
			status:  http.StatusFound,
			loc:     "",
			wantErr: true,
		},
		{
			name:    "non-redirect status",
			status:  http.StatusOK,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defaultOpenCodeHTTPClient = &http.Client{
				CheckRedirect: func(req *http.Request, via []*http.Request) error {
					return http.ErrUseLastResponse
				},
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.Method != http.MethodHead {
						t.Errorf("method = %q, want HEAD", r.Method)
					}
					hdr := make(http.Header)
					if tt.loc != "" {
						hdr.Set("Location", tt.loc)
					}
					return &http.Response{
						StatusCode: tt.status,
						Header:     hdr,
						Body:       io.NopCloser(strings.NewReader("")),
					}, nil
				}),
			}

			got, err := fetchOpenCodeLatestTag(context.Background())
			if (err != nil) != tt.wantErr {
				t.Fatalf("fetchOpenCodeLatestTag() err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.wantTag {
				t.Errorf("fetchOpenCodeLatestTag() = %q, want %q", got, tt.wantTag)
			}
		})
	}
}
