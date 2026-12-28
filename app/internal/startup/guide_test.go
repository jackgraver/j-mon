package startup

import (
	"regexp"
	"strings"
	"testing"

	agentguide "j-mon/internal/guide"
)

func TestGuideIsValid(t *testing.T) {
	if err := guideDoc.Check(); err != nil {
		t.Error(err)
	}
}

func TestGuideExamplesParse(t *testing.T) {
	examples := regexp.MustCompile(`(?m)^    j-mon (.+)$`).FindAllStringSubmatch(agentguide.Text(), -1)
	if len(examples) == 0 {
		t.Fatal("the guide has no examples")
	}
	word := regexp.MustCompile(`"[^"]*"|\S+`)
	for _, example := range examples {
		line, _, _ := strings.Cut(example[1], " #")
		var args []string
		for _, arg := range word.FindAllString(line, -1) {
			args = append(args, strings.Trim(arg, `"`))
		}
		app, _, _ := testApp(t, nil)
		if _, _, _, err := app.Parse(args); err != nil {
			t.Errorf("j-mon %s: %v", line, err)
		}
	}
}

func TestGuideShortIsOnlyTheSummary(t *testing.T) {
	app, stdout, stderr := testApp(t, nil)
	if code := app.Run([]string{"guide", "--short"}); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if out := stdout.String(); !strings.Contains(out, "Pull first") || strings.Contains(out, "## Checking a change") {
		t.Errorf("guide --short printed:\n%s", out)
	}
}
