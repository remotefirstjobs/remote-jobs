package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const qaAnswer = `{"_README_": "docs", "page": 0, "jobs_count": 2, "jobs": [
{"id": "qa-lead-1", "url": "https://remotefirstjobs.com/companies/pairsoft/jobs/qa-lead-1",
 "company_name": "Pair & Soft www.evil.example https://evil.example/p", "company_logo": "https://cdn.example.com/logo.webp",
 "title": "QA | Lead [Senior] <Remote>", "category": "qa", "seniority": "senior",
 "description": "<p>Secret description text</p>", "salary_min": 90000, "salary_max": 120000,
 "locations": ["United States", "Canada", "contact@example.test"], "published_at": "2026-12-10T09:20:39"},
{"id": "qa-other-2", "url": "https://jobs.example.com/apply/qa-other-2",
 "company_name": "Elsewhere", "company_logo": "", "title": "Offsite QA", "category": "qa",
 "seniority": "middle", "description": "", "salary_min": 0, "salary_max": 0,
 "locations": [], "published_at": "2026-12-09T08:00:00"},
{"id": "qa-undated-3", "url": "https://remotefirstjobs.com/jobs/qa-undated-3",
 "company_name": "Undated", "company_logo": "", "title": "Undated QA", "category": "qa",
 "seniority": "middle", "description": "", "salary_min": 0, "salary_max": 0,
 "locations": [], "published_at": "yesterday"}]}`

func serve(t *testing.T, answers map[string]string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := answers[r.URL.Query().Get("category")]
		if !ok {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	old := apiURL
	apiURL = srv.URL
	t.Cleanup(func() { apiURL = old })
}

func TestPreviewKeepsTheNewestOfIdenticalRows(t *testing.T) {
	jobs := []job{
		{ID: "3", Title: "Lead", Company: "Acme", Locations: []string{"Canada"}},
		{ID: "2", Title: "Lead", Company: "Acme", Locations: []string{"Canada"}},
		{ID: "1", Title: "Lead", Company: "Acme", Locations: []string{"France"}},
	}
	got := preview(jobs)
	if len(got) != 2 || got[0].ID != "3" || got[1].ID != "1" || jobs[1].ID != "2" {
		t.Fatalf("unexpected preview: %+v", got)
	}
}

func TestRunWritesJobRows(t *testing.T) {
	serve(t, map[string]string{"qa": qaAnswer})
	out := t.TempDir()

	if err := run([]string{"-categories", "qa", "-out", out}); err != nil {
		t.Fatal(err)
	}

	row := `| [QA \| Lead \[Senior\] &lt;Remote&gt;](https://remotefirstjobs.com/companies/pairsoft/jobs/qa-lead-1) | Pair &amp; Soft \[removed\] \[removed\] | `
	for _, name := range []string{"categories/qa.md", "README.md"} {
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		got := string(b)
		if !strings.Contains(got, row) {
			t.Errorf("%s lacks the job row %q:\n%s", name, row, got)
		}
		for _, want := range []string{"$90k-$120k", "United States, Canada, \\[removed\\]", "2026-12-10"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s lacks %q:\n%s", name, want, got)
			}
		}
		for _, banned := range []string{"Secret description", "cdn.example.com", "jobs.example.com", "Offsite QA", "Undated QA", "contact", "example.test", "evil.example/p"} {
			if strings.Contains(got, banned) {
				t.Errorf("%s holds %q:\n%s", name, banned, got)
			}
		}
	}
}

func TestRunWritesNothingWhenARequestFails(t *testing.T) {
	for name, answer := range map[string]string{
		"an error status": "",
		"no jobs":         `{"page": 0, "jobs_count": 0, "jobs": []}`,
	} {
		t.Run(name, func(t *testing.T) {
			answers := map[string]string{"qa": qaAnswer}
			if answer != "" {
				answers["design"] = answer
			}
			serve(t, answers)
			out := t.TempDir()

			if err := run([]string{"-categories", "qa,design", "-out", out}); err == nil {
				t.Fatal("run succeeded with a failed category request")
			}

			entries, err := os.ReadDir(out)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("output directory has %d new entries, want none", len(entries))
			}
		})
	}
}

func TestRunKeepsContactDetailsOutOfMarkdown(t *testing.T) {
	serve(t, map[string]string{"qa": `{"jobs":[
		{"id":"ok","title":"QA +1 (202) 555-0142","company_name":"Acme","locations":["www.example.test/contact"],
		 "url":"https://remotefirstjobs.com/jobs/qa-2026-123456","published_at":"2026-12-10T09:20:39"},
		{"id":"private","title":"Call us","url":"https://remotefirstjobs.com/jobs/qa-12025550142-123457",
		 "published_at":"2026-12-10T09:20:39"}
	]}`})
	out := t.TempDir()
	if err := run([]string{"-categories", "qa", "-out", out}); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"README.md", "categories/qa.md"} {
		b, err := os.ReadFile(filepath.Join(out, file))
		if err != nil {
			t.Fatal(err)
		}
		body := string(b)
		if !strings.Contains(body, "/jobs/qa-2026-123456") || strings.Contains(body, "555-0142") ||
			strings.Contains(body, "example.test/contact") || strings.Contains(body, "12025550142") {
			t.Errorf("%s must retain the safe listing and omit contact details", file)
		}
	}
}
