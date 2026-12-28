package label

import "testing"

func TestFromKeepsNoArguments(t *testing.T) {
	for command, want := range map[string]string{
		"/usr/bin/go test -run X ./...":        "go test",
		"npm run --token=hunter2":              "npm run",
		"node /srv/app.js hunter2":             "node",
		"psql postgres://u:hunter2@h/db":       "psql",
		"TOKEN=hunter2 node app.js":            "unknown",
		"/x/TOKEN=hunter2":                     "unknown",
		"postgres: user hunter2 idle":          "postgres",
		`"node" app.js`:                        "node",
		"python hunter":                        "python",
		"npx hunter":                           "npx",
		"make hunter":                          "make",
		"npm hunter":                           "npm",
		"":                                     "unknown",
		"-bash":                                "-bash",
		"next-server (v15) https://u:hunter2@": "next-server",
	} {
		if got := From(command); got != want {
			t.Errorf("%q: %q, want %q", command, got, want)
		}
	}
}
