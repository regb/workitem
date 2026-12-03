package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func TestBinaryPromptTemplates(t *testing.T) {
	f := newBinaryFixture(t)
	f.run("repo", "add", "project", "--from", f.source, "--branch", "main")
	path := filepath.Join(f.root, "prompt.md")
	source := "---\ntitle: Task {{focus}}\nlabels: [template-label]\n---\nInvestigate {{focus}} in {{repo}}.\n"
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	f.run("prompt", "add", "investigate", "--file", path)
	if got := string(f.run("prompt", "show", "investigate")); got != source {
		t.Fatal(got)
	}
	var created v1.CreateItemResponse
	f.json(&created, "new", "--repo", "project", "--prompt-template", "investigate", "--var", "focus=errors")
	if created.Item.Title != "Task errors" || strings.Join(created.Item.Labels, ",") != "template-label" {
		t.Fatal(created.Item)
	}
	var shown v1.GetItemResponse
	f.json(&shown, "show", created.Item.Id)
	if !strings.Contains(shown.Description, "Investigate errors in project.") {
		t.Fatal(shown.Description)
	}
	var schedule v1.PutScheduleResponse
	f.json(&schedule, "schedule", "add", "--repo", "project", "--in", "2h", "--prompt-template", "investigate", "--var", "focus=CI", "--disabled")
	if schedule.Schedule.Template.GetName() != "investigate" || schedule.Schedule.Template.Variables["focus"] != "CI" {
		t.Fatal(schedule.Schedule)
	}
	f.run("schedule", "rm", schedule.Schedule.Id)
	f.run("prompt", "remove", "investigate")
}
