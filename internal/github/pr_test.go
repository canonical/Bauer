package github

import "testing"

func TestParseOpenPullRequest(t *testing.T) {
	t.Run("none open", func(t *testing.T) {
		pr, err := parseOpenPullRequest([]byte(`[]`))
		if err != nil || pr != nil {
			t.Fatalf("got %+v, %v; want nil, nil", pr, err)
		}
	})

	t.Run("one open", func(t *testing.T) {
		pr, err := parseOpenPullRequest([]byte(`[{"number":82,"url":"https://github.com/o/r/pull/82","title":"T"}]`))
		if err != nil {
			t.Fatal(err)
		}
		if pr == nil || pr.Number != 82 || pr.URL != "https://github.com/o/r/pull/82" || pr.Title != "T" {
			t.Errorf("got %+v", pr)
		}
	})

	t.Run("invalid output is an error, not 'no PR'", func(t *testing.T) {
		if _, err := parseOpenPullRequest([]byte(`not json`)); err == nil {
			t.Error("expected an error for malformed output")
		}
	})
}

func TestParsePRURL(t *testing.T) {
	owner, repo, number, err := parsePRURL("https://github.com/Ataku-B/canonical.com/pull/2")
	if err != nil || owner != "Ataku-B" || repo != "canonical.com" || number != "2" {
		t.Errorf("got %q %q %q, %v", owner, repo, number, err)
	}
	for _, bad := range []string{"", "https://github.com/o/r", "https://github.com/o/r/issues/3", "garbage"} {
		if _, _, _, err := parsePRURL(bad); err == nil {
			t.Errorf("parsePRURL(%q) should fail", bad)
		}
	}
}
