package heavy

import "testing"

func TestServes(t *testing.T) {
	for _, c := range []string{
		"next dev", "vite", "node /a/node_modules/.bin/vite", `C:\node.exe C:\a\node_modules\next\dist\bin\next dev`,
		"webpack serve", "nodemon app.js", "python3 -m http.server 8000", "node --watch server.js", "tsc -w",
		"npm run dev", "npm start", "pnpm dev", "node /usr/lib/node_modules/npm/bin/npm-cli.js run dev",
		"npx vite", "vitest watch", "cargo watch -x test", "http-server", "npm run test:watch",
	} {
		if !Serves(c) {
			t.Errorf("Serves(%q) = false, want true", c)
		}
	}
	for _, c := range []string{
		"", "node app.js", "node migrate.js", "node vite.js", "vite build", "next build", "go test ./...",
		"ffmpeg -i a.mp4 b.mp4", "npm run build", "npm run build:dev", "npm install", "ssh host", "tmux new",
		"screen -S a", "docker run image", "echo vite", "node -e x; vite", "remotion render",
	} {
		if Serves(c) {
			t.Errorf("Serves(%q) = true, want false", c)
		}
	}
}

func TestJob(t *testing.T) {
	for _, c := range []string{
		"ffmpeg -i a.mp4 b.mp4", "go test ./...", "next build", "npm run build", "/usr/bin/make -j4",
		"node /a/node_modules/.bin/next build", `C:\node.exe C:\a\node_modules\.bin\remotion render`,
	} {
		if !Job(c) {
			t.Errorf("Job(%q) = false, want true", c)
		}
	}
	for _, c := range []string{"", "node app.js", "next dev", "vite", "tsc -w", "conhost", "python3 -m http.server 8000", "node /a/node_modules/.bin/vite"} {
		if Job(c) {
			t.Errorf("Job(%q) = true, want false", c)
		}
	}
}
