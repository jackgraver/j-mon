package view

import (
	"strings"
	"testing"
	"time"

	"j-mon/internal/problems"
)

func renderProblems(t *testing.T, r problems.Report, logs, color bool) string {
	t.Helper()
	o := testOptions()
	o.Color = color
	if logs {
		r.LogsAt = o.Now
	}
	return render(t, func(b *strings.Builder) error { return Problems(b, r, ProblemOptions{CanPull: true}, o) })
}

func TestProblemsVerdict(t *testing.T) {
	disk := problems.Problem{Severity: levelCrit, Host: "web-01", Subject: "disk /", Detail: "95% of space used", Since: now.Add(-3 * time.Hour), OrEarlier: true}
	cpu := problems.Problem{Severity: levelWarn, Host: "web-02", Subject: "CPU", Detail: "80% busy"}
	unseen := problems.Unchecked{Host: "db-01", Why: "no samples"}
	partly := problems.Unchecked{Host: "web-01", What: "logs", Why: "permission denied"}

	cases := []struct {
		name      string
		report    problems.Report
		want, not []string
	}{
		{"no hosts", problems.Report{}, []string{"nothing was checked"}, []string{"No problems"}},
		{"all clear", problems.Report{Seen: 2}, []string{"No problems on 2 servers."}, []string{"NOT CHECKED", "could not"}},
		{"clear in part", problems.Report{Seen: 1, Unchecked: []problems.Unchecked{partly}},
			[]string{"No problems on 1 server.", "NOT CHECKED", "permission denied"}, nil},
		{"one unseen", problems.Report{Seen: 1, Unseen: 1, Unchecked: []problems.Unchecked{unseen}},
			[]string{"No problems on 1 server, but 1 server could not be checked.", "db-01", "everything", "no samples"}, nil},
		{"none seen", problems.Report{Unseen: 2, Unchecked: []problems.Unchecked{unseen}},
			[]string{"Unknown: 2 servers could not be checked"}, []string{"No problems"}},
		{"old", problems.Report{Unseen: 1, Old: 1, SeenHosts: []problems.SeenHost{{ID: "web-01", At: now.Add(-23 * time.Minute)}}},
			[]string{"No problems on web-01 as of 23m ago.", "To bring this up to date: j-mon problems -pull"}, []string{"could not", "Unknown"}},
		{"problems", problems.Report{Seen: 2, Problems: []problems.Problem{disk, cpu}},
			[]string{"CRIT  web-01  disk /", "over 3h ago", "2 problems  ·  1 critical  ·  1 warning  ·  2 servers checked"}, []string{"No problems", "muted"}},
		{"a burst", problems.Report{Seen: 1, Bursts: []problems.Problem{{ID: "x", Host: "web-01", Subject: "caddy", Detail: "logged 6 errors", Since: now.Add(-4 * time.Minute)}}},
			[]string{"No problems on 1 server.\n\nRECENT BURSTS OF ERRORS\nweb-01  caddy  logged 6 errors  began 4m ago  " + problems.ShortID("x")}, []string{"1 problem"}},
		{"all muted", problems.Report{Seen: 2, Muted: []problems.Problem{cpu}},
			[]string{"No other problems on 2 servers.", "1 muted; -all shows them."}, []string{"80% busy"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderProblems(t, tc.report, true, false)
			for _, s := range tc.want {
				if !strings.Contains(got, s) {
					t.Errorf("missing %q in:\n%s", s, got)
				}
			}
			for _, s := range tc.not {
				if strings.Contains(got, s) {
					t.Errorf("unwanted %q in:\n%s", s, got)
				}
			}
			if strings.Contains(got, "\x1b") {
				t.Errorf("escape codes without colour: %q", got)
			}
			if coloured := stripANSI(renderProblems(t, tc.report, true, true)); coloured != got {
				t.Errorf("colour changes the text:\n%s\n%s", coloured, got)
			}
		})
	}
}

func TestProblemsDefusesForeignText(t *testing.T) {
	r := problems.Report{Seen: 1, Problems: []problems.Problem{{Severity: levelCrit, Host: "web", Subject: "host", Detail: "ssh:\n\x1b[2Jboo"}}}
	if got := renderProblems(t, r, true, false); strings.Contains(got, "\x1b") || !strings.Contains(got, "ssh:[2Jboo") {
		t.Errorf("got %q", got)
	}
}

func TestProblemsSaysLogsWereNotRead(t *testing.T) {
	if got := renderProblems(t, problems.Report{Seen: 1}, false, false); !strings.Contains(got, "-logs") {
		t.Errorf("got %q", got)
	}
}

func TestProblemsListsMuted(t *testing.T) {
	r := problems.Report{Seen: 1, Muted: []problems.Problem{{ID: "cpu/web/", Severity: levelWarn, Host: "web", Subject: "CPU", Detail: "80% busy"}}}
	got := render(t, func(b *strings.Builder) error {
		return Problems(b, r, ProblemOptions{ShowMuted: true}, testOptions())
	})
	if !strings.Contains(got, "MUTED\n") || !strings.Contains(got, "80% busy") || !strings.Contains(got, problems.ShortID("cpu/web/")) {
		t.Errorf("got %q", got)
	}
}

func TestProblemsShowsWhatIsFine(t *testing.T) {
	report := func(hosts ...string) (r problems.Report) {
		for i, id := range hosts {
			r.Seen++
			r.SeenHosts = append(r.SeenHosts, problems.SeenHost{ID: id, At: now.Add(-time.Duration(i+1) * time.Minute)})
			r.Checked = append(r.Checked, problems.Checked{Host: id, What: "disks", Result: "40% full"},
				problems.Checked{Host: id, What: "load", Result: "CPU 5%"})
		}
		r.Unchecked = []problems.Unchecked{{Host: "a", What: "routes", Why: "quiet", Routine: true}}
		return r
	}
	for _, tc := range []struct {
		report problems.Report
		want   string
	}{
		{report("a"), "No problems on a as of 1m ago.\n\nCHECKED, NO PROBLEMS\ndisks  40% full\nload   CPU 5%\n"},
		{report("a", "b"), "No problems on a, b as of 2m ago.\n\n" +
			"SERVER  FOUND        AS OF   FINE         NOT CHECKED\n" +
			"a       no problems  1m ago  disks, load  —\n" +
			"b       no problems  2m ago  disks, load  —\n\n" +
			"For the figures of one server: j-mon problems <server>\n"},
	} {
		if got := renderProblems(t, tc.report, true, false); got != tc.want {
			t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
		}
	}
}

func TestProblemsSummaryOfServersInTrouble(t *testing.T) {
	r := problems.Report{
		Seen: 1, Unseen: 1, SeenHosts: []problems.SeenHost{{ID: "a", At: now}},
		Problems: []problems.Problem{{Severity: levelWarn, Host: "a", Subject: "CPU", Detail: "80% busy"}},
		Unchecked: []problems.Unchecked{
			{Host: "a", What: "logs", Why: "permission denied"}, {Host: "b", Why: "no samples"},
		},
	}
	got := renderProblems(t, r, true, false)
	for _, want := range []string{"a       1 problem  0s ago  —     logs\n", "b  everything  no samples"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "permission denied") {
		t.Errorf("a summary gives every reason:\n%s", got)
	}

	one := render(t, func(b *strings.Builder) error { return Problems(b, r, ProblemOptions{Server: "a"}, testOptions()) })
	if !strings.Contains(one, "permission denied") || !strings.Contains(one, "j-mon problems a -logs") || strings.Contains(one, "<server>") {
		t.Errorf("one server:\n%s", one)
	}
}
