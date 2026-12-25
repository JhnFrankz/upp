package doctor

import (
	"context"
	"net/http"
	"net/url"
	"testing"
)

func TestDiagnose_SkipNetwork(t *testing.T) {
	deps := baseTestDeps(t)
	deps.SkipNetwork = true
	deps.HTTPGet = func(ctx context.Context, target string) (int, error) {
		t.Fatalf("HTTPGet called unexpectedly for %s when SkipNetwork is true", target)
		return 200, nil
	}

	results := Diagnose(context.Background(), deps)
	for _, r := range results {
		if r.Category == "Network" {
			t.Errorf("unexpected Network check result when SkipNetwork=true: %+v", r)
		}
	}
}

func TestDefaultDoctorHTTPClient_HTTPSOnlyRedirect(t *testing.T) {
	if defaultDoctorHTTPClient.CheckRedirect == nil {
		t.Fatal("defaultDoctorHTTPClient.CheckRedirect is nil, want HTTPS-only redirect policy")
	}
	httpURL, _ := url.Parse("http://example.com/")
	if err := defaultDoctorHTTPClient.CheckRedirect(&http.Request{URL: httpURL}, nil); err == nil {
		t.Fatal("CheckRedirect allowed downgrade to http://, want error")
	}
	httpsURL, _ := url.Parse("https://example.com/")
	if err := defaultDoctorHTTPClient.CheckRedirect(&http.Request{URL: httpsURL}, nil); err != nil {
		t.Fatalf("CheckRedirect rejected https:// redirect: %v", err)
	}
	tooMany := make([]*http.Request, 10)
	if err := defaultDoctorHTTPClient.CheckRedirect(&http.Request{URL: httpsURL}, tooMany); err == nil {
		t.Fatal("CheckRedirect allowed 11th redirect, want error")
	}
}
