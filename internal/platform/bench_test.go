package platform

import "testing"

func BenchmarkList(b *testing.B) {
	for b.Loop() {
		if _, err := List(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkListeningPorts(b *testing.B) {
	for b.Loop() {
		if _, err := listeningPorts(); err != nil {
			b.Fatal(err)
		}
	}
}
