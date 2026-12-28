package heavy

import (
	"path"
	"slices"
	"strings"
)

func heavyKind(k string) verdict { return verdict{kind: k} }

// Words in a script, target or task name.
var (
	serving = []string{"dev", "start", "serve", "preview", "watch"}
	working = []string{"build", "test", "render", "bundle", "compile", "export", "typecheck"}
)

// named judges a script, target or task by the words in its name.
func named(runner, name string) verdict {
	words := strings.FieldsFunc(name, func(r rune) bool { return strings.ContainsRune(":-_./#", r) })
	builds := slices.ContainsFunc(words, func(w string) bool { return slices.Contains(working, w) })
	for _, w := range words {
		if slices.Contains(serving, w) {
			// build:dev builds; only test:watch and the like stay up.
			if builds && !slices.Contains(words, "watch") {
				return veto
			}
			return server
		}
	}
	for _, w := range words {
		if slices.Contains(working, w) {
			return heavyKind(runner + " " + w)
		}
	}
	return verdict{}
}

// first returns the subcommand and what follows it, skipping leading flags.
func first(args []string, valued ...string) (string, []string) {
	w := options(args, valued...)
	if len(w) == 0 {
		return "", nil
	}
	return w[0], w[1:]
}

func watching(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		flag, value, _ := strings.Cut(a, "=")
		return (flag == "--watch" || flag == "--watchAll") && value != "false"
	})
}

// tool judges a program by its name and subcommand, never by other arguments.
func tool(name string, args []string) verdict {
	switch name {
	case "tmux", "screen", "systemd-run", "ssh", "watch":
		return veto
	case "nodemon", "uvicorn", "webpack-dev-server", "http-server":
		return server
	case "hobb":
		if sub, _ := first(args); sub == "enter" {
			return veto
		}
		return verdict{}
	case "docker", "docker-compose":
		return docker(name, args)
	}
	if slices.Contains(talkers, name) {
		return verdict{}
	}
	if watching(args) {
		return server
	}
	if has(args, "--help", "-help", "-h", "--version", "-version") {
		return verdict{}
	}
	sub, rest := first(args)
	switch name {
	case "ffmpeg":
		return ffmpeg(args)
	case "blender":
		if has(args, "-b", "--background") && !has(args, "-v") {
			return heavyKind("blender")
		}
	case "remotion", "hyperframes":
		if sub == "render" {
			return heavyKind(name + " render")
		}
		if sub == "preview" || sub == "studio" {
			return server
		}
	case "go":
		sub, _ = first(args, "-C")
		if slices.Contains([]string{"build", "test", "install", "vet"}, sub) {
			return heavyKind("go " + sub)
		}
	case "cargo":
		return cargo(args)
	case "make", "ninja":
		return makeLike(name, args)
	case "cmake":
		if has(args, "--build") && !has(args, "clean") {
			return heavyKind("cmake build")
		}
	case "npm", "pnpm", "yarn", "bun":
		return packages(name, args)
	case "npx", "bunx":
		return runner(args)
	case "next", "vite", "astro", "nuxt", "nuxi":
		if sub == "build" {
			return heavyKind(name + " build")
		}
		if slices.Contains(serving, sub) || name == "vite" && sub == "" {
			return server
		}
	case "webpack", "rollup", "esbuild":
		if sub == "serve" || has(args, "-w") || slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--serve") }) {
			return server
		}
		if !has(args, "-v") && (name == "webpack" || len(args) > 0) {
			return heavyKind(name)
		}
	case "tsc":
		if has(args, "-w") {
			return server
		}
		if !has(args, "-v", "--init", "--showConfig", "--all") {
			return heavyKind("tsc")
		}
	case "turbo", "nx":
		return tasks(name, args)
	case "playwright":
		if sub == "test" {
			if has(rest, "--ui") {
				return server
			}
			if !has(rest, "--list") {
				return heavyKind("playwright test")
			}
		}
	case "vitest":
		if sub == "watch" || sub == "dev" || has(args, "--ui", "-w") {
			return server
		}
		if sub == "run" || has(args, "--run") {
			return heavyKind("vitest run")
		}
	case "jest":
		if !has(args, "--listTests", "--clearCache", "--showConfig") {
			return heavyKind("jest")
		}
	case "pytest":
		if !has(args, "--collect-only", "--co", "--fixtures", "--markers", "-V") {
			return heavyKind("pytest")
		}
	case "pip", "pip3":
		if sub == "install" && !has(rest, "--dry-run") {
			return heavyKind("pip install")
		}
	case "uv":
		if sub == "pip" {
			sub, _ = first(rest)
		}
		if sub == "install" || sub == "sync" {
			return heavyKind("uv " + sub)
		}
	case "gradle", "gradlew", "mvn":
		return jvm(name, args)
	}
	if strings.HasPrefix(name, "python") {
		return python(args)
	}
	return verdict{}
}

func python(args []string) verdict {
	for i, a := range args {
		if a == "-m" && i+1 < len(args) {
			switch m := args[i+1]; m {
			case "pytest", "pip":
				return tool(m, args[i+2:])
			case "http.server":
				return server
			}
			return verdict{}
		}
		if !strings.HasPrefix(a, "-") || a == "-c" {
			break
		}
	}
	return verdict{}
}

// ffmpeg is heavy when it has an input and ends in something to write.
func ffmpeg(args []string) verdict {
	if has(args, "-formats", "-codecs", "-encoders", "-decoders", "-filters", "-pix_fmts", "-protocols", "-devices",
		"-muxers", "-demuxers", "-bsfs", "-layouts", "-sample_fmts", "-colors", "-hwaccels", "-buildconf", "-L", "-?") {
		return verdict{}
	}
	n := len(args)
	if n < 3 || !has(args, "-i") || args[n-2] == "-i" {
		return verdict{}
	}
	if last := args[n-1]; last != "-" && strings.HasPrefix(last, "-") {
		return verdict{}
	}
	return heavyKind("ffmpeg")
}

func cargo(args []string) verdict {
	if len(args) > 0 && strings.HasPrefix(args[0], "+") {
		args = args[1:]
	}
	sub, rest := first(args, "--manifest-path", "--config", "--color", "-C", "-Z")
	switch sub {
	case "watch":
		return server
	case "run":
		if i := slices.Index(rest, "--"); i >= 0 {
			rest = rest[:i]
		}
		if !has(rest, "--release", "-r") {
			return verdict{}
		}
	case "build", "test", "install", "check", "clippy":
		if has(rest, "--list") {
			return verdict{}
		}
	default:
		return verdict{}
	}
	return heavyKind("cargo " + sub)
}

func makeLike(name string, args []string) verdict {
	if has(args, "-n", "--dry-run", "--just-print", "-q", "--question", "-p", "-v", "-t") {
		return verdict{}
	}
	targets, idle := 0, 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-C" || a == "-f" || a == "-o" || a == "-I":
			i++
		case strings.HasPrefix(a, "-") || assignment(a) || strings.Trim(a, "0123456789") == "":
		default:
			targets++
			if v := named(name, a); v.veto {
				return v
			}
			if slices.Contains([]string{"clean", "distclean", "help"}, a) {
				idle++
			}
		}
	}
	if targets > 0 && targets == idle {
		return verdict{}
	}
	return heavyKind(name)
}

func packages(name string, args []string) verdict {
	valued := []string{"--prefix", "-C", "--dir", "--cwd", "--filter", "-F", "--workspace"}
	if name == "npm" {
		valued = append(valued, "-w") // pnpm's -w takes no value
	}
	sub, rest := first(args, valued...)
	switch sub {
	case "":
		if name == "yarn" {
			return heavyKind("yarn install")
		}
	case "install", "i", "ci", "add", "test":
		if has(rest, "--dry-run") {
			return verdict{}
		}
		if sub == "i" {
			sub = "install"
		}
		return heavyKind(name + " " + sub)
	case "run", "run-script":
		script, _ := first(rest, valued...)
		return named(name, script)
	case "exec", "dlx", "x":
		return runner(rest)
	case "start":
		return server
	// These take a name that is not a script.
	case "view", "info", "show", "why", "ls", "list", "outdated", "remove", "uninstall", "rm", "link", "unlink",
		"create", "init", "config", "cache", "search", "help", "pack", "publish", "audit", "update", "up":
	default:
		if name == "bun" && sub == "build" {
			return heavyKind("bun build")
		}
		if name == "pnpm" || name == "yarn" {
			if v := tool(sub, rest); v != (verdict{}) {
				return v
			}
			return named(name, sub)
		}
	}
	return verdict{}
}

// Tools a package runner may start.
var runnable = []string{"remotion", "hyperframes", "next", "vite", "astro", "nuxt", "nuxi", "webpack", "rollup", "esbuild",
	"tsc", "turbo", "nx", "playwright", "vitest", "jest", "nodemon", "http-server"}

// runner judges what npx, bunx or pnpm exec starts.
func runner(args []string) verdict {
	name, rest := first(args, "-p", "--package")
	if at := strings.LastIndexByte(name, '@'); at > 0 {
		name = name[:at] // a version
	}
	switch name {
	case "@remotion/cli":
		name = "remotion"
	case "@playwright/test":
		name = "playwright"
	default:
		name = path.Base(name)
	}
	if slices.Contains(runnable, name) {
		return tool(name, rest)
	}
	return verdict{}
}

func tasks(name string, args []string) verdict {
	sub, rest := first(args)
	if sub != "run" && sub != "run-many" {
		rest = append([]string{sub}, rest...)
	}
	var out verdict
	for _, a := range rest {
		// nx writes project:task, so look at every word of each name.
		v := named(name, a)
		if v.veto {
			return v
		}
		if out.kind == "" {
			out = v
		}
	}
	return out
}

func docker(name string, args []string) verdict {
	compose := name == "docker-compose"
	sub, rest := first(args, "-H", "--host", "--context", "-f", "--file", "-p", "--project-name", "--project-directory", "--profile", "--env-file")
	if !compose && (sub == "compose" || sub == "buildx") {
		compose = sub == "compose"
		sub, rest = first(rest, "-f", "--file", "-p", "--project-name", "--project-directory", "--profile", "--env-file", "--builder")
	}
	switch {
	case sub == "run" && !compose:
		return veto
	case sub == "watch":
		return veto
	case sub != "build" || has(rest, "--help"):
		return verdict{}
	case compose:
		return heavyKind("docker compose build")
	}
	return heavyKind("docker build")
}

func jvm(name string, args []string) verdict {
	if has(args, "-v", "--stop", "--status", "--dry-run", "-m") {
		return verdict{}
	}
	found := false
	for _, a := range args {
		switch {
		case strings.HasSuffix(a, "bootRun") || a == "--continuous" || a == "-t" && name != "mvn":
			return server
		case strings.HasSuffix(a, ":run") || a == "run":
			return veto
		case strings.HasPrefix(a, "-"):
		case !slices.Contains([]string{"clean", "help", "tasks", "projects", "properties", "dependencies", "wrapper", "init"}, a) && !strings.Contains(a, "help:") && !strings.Contains(a, "dependency:"):
			found = true
		}
	}
	if !found {
		return verdict{}
	}
	if name == "gradlew" {
		name = "gradle"
	}
	return heavyKind(name)
}
