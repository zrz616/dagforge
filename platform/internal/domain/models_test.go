package domain

import "testing"

func TestBuildLocalReproCommand(t *testing.T) {
	got := BuildLocalReproCommand(
		"examples/pulsegate/.dagger",
		"ci",
		"abc1234",
		map[string]string{
			"env":     "staging",
			"message": "hello world",
		},
		[]string{"HARBOR_TOKEN", "SONAR_TOKEN"},
	)

	want := "git checkout abc1234 && dagger call -m examples/pulsegate/.dagger ci --env=staging --message='hello world' --harbor-token=env:HARBOR_TOKEN --sonar-token=env:SONAR_TOKEN"
	if got != want {
		t.Fatalf("unexpected repro command:\ngot:  %s\nwant: %s", got, want)
	}
}
