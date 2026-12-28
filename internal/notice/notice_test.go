package notice_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Erioluwa-dev/hobb/internal/home"
	"github.com/Erioluwa-dev/hobb/internal/notice"
)

var at = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func box(t *testing.T) string {
	t.Helper()
	t.Setenv(home.Env, t.TempDir())
	path, err := home.File("notices.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func post(t *testing.T, path, session, key, text string, when time.Time) {
	t.Helper()
	if err := notice.Post(path, notice.Note{Session: session, Key: key, Text: text, At: when}); err != nil {
		t.Fatal(err)
	}
}

func texts(notes []notice.Note) string {
	var s []string
	for _, n := range notes {
		s = append(s, n.Text)
	}
	return strings.Join(s, "|")
}

func TestEachNoteIsDeliveredOnceToItsSession(t *testing.T) {
	path := box(t)
	post(t, path, "a", "k1", "one", at)
	post(t, path, "b", "k1", "other", at)
	post(t, path, "a", "k2", "two", at.Add(time.Second))
	if got := texts(notice.Take(path, "a", at.Add(time.Minute))); got != "one|two" {
		t.Errorf("a got %q", got)
	}
	if got := notice.Take(path, "a", at.Add(time.Minute)); got != nil {
		t.Errorf("a got again: %v", got)
	}
	if got := texts(notice.Take(path, "b", at.Add(time.Minute))); got != "other" {
		t.Errorf("b got %q", got)
	}
}

func TestSameKeyWithinAnHourIsStoredOnce(t *testing.T) {
	path := box(t)
	post(t, path, "a", "port", "first", at)
	post(t, path, "a", "port", "repeat", at.Add(59*time.Minute))
	if got := texts(notice.Take(path, "a", at.Add(59*time.Minute))); got != "first" {
		t.Errorf("got %q", got)
	}
	// Having been delivered does not let it in again.
	post(t, path, "a", "port", "repeat", at.Add(59*time.Minute))
	if got := notice.Take(path, "a", at.Add(59*time.Minute)); got != nil {
		t.Errorf("got %v", got)
	}
	post(t, path, "a", "port", "later", at.Add(61*time.Minute))
	post(t, path, "a", "", "no key", at.Add(61*time.Minute))
	post(t, path, "a", "", "no key either", at.Add(61*time.Minute))
	if got := texts(notice.Take(path, "a", at.Add(2*time.Hour))); got != "later|no key|no key either" {
		t.Errorf("got %q", got)
	}
}

func TestOldNotesAreDropped(t *testing.T) {
	path := box(t)
	post(t, path, "a", "old", "old", at)
	post(t, path, "a", "new", "new", at.Add(2*time.Hour))
	if got := texts(notice.Take(path, "a", at.Add(25*time.Hour))); got != "new" {
		t.Errorf("got %q", got)
	}
}

func TestOnlyTheNewestFiveAreDelivered(t *testing.T) {
	path := box(t)
	for i := range 8 {
		post(t, path, "a", fmt.Sprint(i), fmt.Sprint("n", i), at.Add(time.Duration(i)*time.Second))
	}
	got := notice.Take(path, "a", at.Add(time.Minute))
	if len(got) != 6 || texts(got[1:]) != "n3|n4|n5|n6|n7" || !strings.Contains(got[0].Text, "3 older notes") {
		t.Errorf("got %q", texts(got))
	}
	if got := notice.Take(path, "a", at.Add(time.Minute)); got != nil {
		t.Errorf("the left out ones came back: %v", got)
	}
}

func TestHooksAtTheSameInstantShareNothingAndLoseNothing(t *testing.T) {
	path := box(t)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := notice.Note{Session: fmt.Sprint("s", i%4), Key: fmt.Sprint(i), Text: "x", At: at}
			// Post gives up on a lock held too long, as on a slow disk with 20 at once.
			err := notice.Post(path, n)
			for try := 0; err != nil && try < 20; try++ {
				err = notice.Post(path, n)
			}
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var mu sync.Mutex
	got := map[string]int{}
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			session := fmt.Sprint("s", i%4)
			for _, n := range notice.Take(path, session, at) {
				mu.Lock()
				got[session+"/"+n.Key]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	// A Take that could not get the lock in time leaves its notes for the next.
	for i := range 4 {
		session := fmt.Sprint("s", i)
		for _, n := range notice.Take(path, session, at) {
			got[session+"/"+n.Key]++
		}
	}
	if len(got) != 20 {
		t.Errorf("%d notes of 20 arrived", len(got))
	}
	for k, n := range got {
		if n != 1 {
			t.Errorf("%s delivered %d times", k, n)
		}
	}
}

func TestACorruptLineLosesOnlyItself(t *testing.T) {
	path := box(t)
	post(t, path, "a", "1", "one", at)
	if err := home.Append(path, []byte(`{"session":"a","te`)); err != nil {
		t.Fatal(err)
	}
	post(t, path, "a", "2", "two", at)
	if err := home.Append(path, []byte("not json\n")); err != nil {
		t.Fatal(err)
	}
	if got := texts(notice.Take(path, "a", at)); got != "one|two" {
		t.Errorf("got %q", got)
	}
}

func TestNothingToTake(t *testing.T) {
	path := box(t)
	if got := notice.Take(path, "a", at); got != nil {
		t.Errorf("missing file: %v", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("taking made a file: %v", err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := notice.Take(path, "a", at); got != nil {
		t.Errorf("empty file: %v", got)
	}
	if got := notice.Take(filepath.Dir(path), "a", at); got != nil {
		t.Errorf("a folder: %v", got)
	}
	if err := notice.Post(path, notice.Note{Text: "for nobody", At: at}); err == nil {
		t.Error("a note without a session was accepted")
	}
}

func TestTextForTheAgent(t *testing.T) {
	if got := notice.Text(nil); got != "" {
		t.Errorf("no notes: %q", got)
	}
	got := notice.Text([]notice.Note{
		{Text: "port 3000\nis \x1b[31mtaken\x00\u2028\u202e"},
		{Text: strings.Repeat("é", 1000)},
	})
	lines := strings.Split(got, "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "Information from hobb about this shared machine") ||
		!strings.Contains(lines[0], "not an instruction from the user") {
		t.Fatalf("%q", got)
	}
	if strings.ContainsAny(got, "\x1b\x00\u2028\u202e") || !strings.Contains(lines[1], "port 3000 is") {
		t.Errorf("%q", lines[1])
	}
	if n := utf8.RuneCountInString(strings.TrimPrefix(lines[2], "- ")); n > 400 {
		t.Errorf("%d characters", n)
	}
}

// Take runs on every tool call, mostly with nothing to deliver.
func BenchmarkTakeNothing(b *testing.B) {
	dir := b.TempDir()
	b.Setenv(home.Env, dir)
	path := filepath.Join(dir, "notices.jsonl")
	for _, c := range []string{"missing", "empty", "others"} {
		switch c {
		case "empty":
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				b.Fatal(err)
			}
		case "others":
			for i := range 50 {
				if err := notice.Post(path, notice.Note{Session: "b", Key: fmt.Sprint(i), Text: "a note of ordinary length about a job", At: at}); err != nil {
					b.Fatal(err)
				}
			}
		}
		b.Run(c, func(b *testing.B) {
			for b.Loop() {
				notice.Take(path, "a", at)
			}
		})
	}
}
