// Command remote-jobs writes markdown lists of the newest remote jobs on remotefirstjobs.com, one per category.
package main

import (
	"bytes"
	"cmp"
	"embed"
	"encoding/json/v2"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"time"
)

var apiURL = "https://remotefirstjobs.com/api/search-jobs"

const userAgent = "remote-jobs-generator (+https://github.com/remotefirstjobs/remote-jobs)"

type category struct {
	Value string
	Title string
}

var categories = []category{
	{"software_development", "Software Development"},
	{"cybersecurity", "Cybersecurity"},
	{"customer_service", "Customer Service"},
	{"design", "Design"},
	{"marketing", "Marketing"},
	{"sales", "Sales"},
	{"product", "Product"},
	{"business", "Business"},
	{"data", "Data"},
	{"devops", "DevOps"},
	{"finance_legal", "Finance & Legal"},
	{"human_resources", "Human Resources"},
	{"qa", "QA"},
	{"writing", "Writing"},
	{"project_management", "Project Management"},
	{"all_others", "All Others"},
}

type job struct {
	ID          string   `json:"id"`
	URL         string   `json:"url"`
	Company     string   `json:"company_name"`
	Title       string   `json:"title"`
	SalaryMin   int      `json:"salary_min"`
	SalaryMax   int      `json:"salary_max"`
	Locations   []string `json:"locations"`
	PublishedAt string   `json:"published_at"`
	Category    category `json:"-"`
}

type categoryJobs struct {
	category
	Jobs []job
}

// The url goes into a markdown link unescaped, so only these exact shapes may pass.
var jobURL = regexp.MustCompile(`^https://remotefirstjobs\.com/(jobs|companies/[A-Za-z0-9_-]+/jobs)/[A-Za-z0-9_-]+$`)

// A word joiner after "www", inside "://" and before "@" stops GitHub from autolinking text off the site.
var markdown = strings.NewReplacer(
	"&", "&amp;", "<", "&lt;", ">", "&gt;",
	`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "|", `\|`,
	"://", ":\u2060//", "@", "\u2060@",
)

var www = regexp.MustCompile(`(?i)www`)

// Do not archive contact details or external links from job metadata in Git.
var contact = regexp.MustCompile(`(?i)(?:https?://|www\.)\S+|[^\s@]+@[^\s@]+\.[^\s@]+`)
var phone = regexp.MustCompile(`\+?[0-9](?:[ ().-]*[0-9]){9,}`)
var jobNumber = regexp.MustCompile(`-[0-9]{6,8}$`)

func escape(s string) string {
	s = contact.ReplaceAllString(s, "[removed]")
	s = phone.ReplaceAllString(s, "[removed]")
	return www.ReplaceAllString(markdown.Replace(strings.Join(strings.Fields(s), " ")), "${0}\u2060")
}

func salary(lo, hi int) string {
	switch {
	case lo < 1000 && hi < 1000, lo > 500000, hi > 500000:
		return ""
	case lo >= 1000 && hi >= 1000 && lo/1000 != hi/1000:
		return fmt.Sprintf("$%dk-$%dk", lo/1000, hi/1000)
	case lo >= 1000:
		return fmt.Sprintf("$%dk", lo/1000)
	default:
		return fmt.Sprintf("$%dk", hi/1000)
	}
}

func location(countries []string) string {
	escaped := make([]string, len(countries))
	for i, c := range countries {
		escaped[i] = escape(c)
	}
	return strings.Join(escaped, ", ")
}

func posted(publishedAt string) string {
	date, _, _ := strings.Cut(publishedAt, "T")
	return date
}

//go:embed templates/*.tmpl
var templateFS embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"escape":   escape,
	"salary":   salary,
	"location": location,
	"posted":   posted,
}).ParseFS(templateFS, "templates/*.tmpl"))

// Published times share one fixed layout, so string order is time order.
func newestFirst(a, b job) int {
	return cmp.Or(strings.Compare(b.PublishedAt, a.PublishedAt), strings.Compare(a.ID, b.ID))
}

func fetch(client *http.Client, c category) ([]job, error) {
	req, err := http.NewRequest(http.MethodGet, apiURL+"?category="+url.QueryEscape(c.Value), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("category %s: %w", c.Value, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("category %s: status %s", c.Value, resp.Status)
	}
	var answer struct {
		Jobs []job `json:"jobs"`
	}
	if err := json.UnmarshalRead(resp.Body, &answer); err != nil {
		return nil, fmt.Errorf("category %s: %w", c.Value, err)
	}
	jobs := slices.DeleteFunc(answer.Jobs, func(j job) bool {
		_, err := time.Parse("2006-01-02T15:04:05", j.PublishedAt)
		// The listing number can follow a year or a reference number in the slug.
		return err != nil || !jobURL.MatchString(j.URL) || phone.MatchString(jobNumber.ReplaceAllString(j.URL, ""))
	})
	// An empty list means a changed or broken answer; writing it would wipe the published list.
	if len(jobs) == 0 {
		return nil, fmt.Errorf("category %s: no job with a remotefirstjobs.com url and a valid date", c.Value)
	}
	for i := range jobs {
		jobs[i].Category = c
	}
	slices.SortFunc(jobs, newestFirst)
	return jobs, nil
}

func parseCategories(list string) ([]category, error) {
	requested := strings.Split(list, ",")
	for _, value := range requested {
		if !slices.ContainsFunc(categories, func(c category) bool { return c.Value == value }) {
			return nil, fmt.Errorf("unknown category %q", value)
		}
	}
	return slices.DeleteFunc(slices.Clone(categories), func(c category) bool {
		return !slices.Contains(requested, c.Value)
	}), nil
}

func render(name string, data any) ([]byte, error) {
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, name, data); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Distinct postings can have identical visible rows. Keep all of them on
// category pages and show only the newest match in the front-page preview.
func preview(sorted []job) []job {
	type row struct{ title, company, category, pay, places, date string }
	seen := make(map[row]bool)
	var result []job
	for _, j := range sorted {
		key := row{escape(j.Title), escape(j.Company), j.Category.Value,
			salary(j.SalaryMin, j.SalaryMax), location(j.Locations), posted(j.PublishedAt)}
		if seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, j)
		if len(result) == 20 {
			break
		}
	}
	return result
}

func run(args []string) error {
	flags := flag.NewFlagSet("remote-jobs", flag.ContinueOnError)
	values := make([]string, len(categories))
	for i, c := range categories {
		values[i] = c.Value
	}
	list := flags.String("categories", strings.Join(values, ","), "comma-separated category values")
	out := flags.String("out", ".", "output directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	picked, err := parseCategories(*list)
	if err != nil {
		return err
	}

	// Every request runs before any write, so a failed request leaves the last list in place.
	client := &http.Client{Timeout: 30 * time.Second}
	lists := make([]categoryJobs, len(picked))
	for i, c := range picked {
		if i > 0 {
			time.Sleep(time.Second)
		}
		jobs, err := fetch(client, c)
		if err != nil {
			return err
		}
		lists[i] = categoryJobs{c, jobs}
	}

	files := map[string][]byte{}
	var newest []job
	seen := make(map[string]bool)
	for _, l := range lists {
		b, err := render("category.md.tmpl", l)
		if err != nil {
			return err
		}
		files[filepath.Join("categories", l.Value+".md")] = b
		for _, j := range l.Jobs {
			if !seen[j.ID] {
				seen[j.ID] = true
				newest = append(newest, j)
			}
		}
	}
	slices.SortFunc(newest, newestFirst)
	readme, err := render("README.md.tmpl", struct {
		Newest     []job
		Categories []categoryJobs
	}{preview(newest), lists})
	if err != nil {
		return err
	}
	files["README.md"] = readme

	if err := os.MkdirAll(filepath.Join(*out, "categories"), 0o755); err != nil {
		return err
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(*out, name), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
