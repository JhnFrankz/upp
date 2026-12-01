package official

import (
	"testing"
)

func BenchmarkAdapterByName_Hit(b *testing.B) {
	tools := []string{"git", "go", "bun", "apt"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, tool := range tools {
			_ = AdapterByName(tool)
		}
	}
}

func BenchmarkAdapterByName_Miss(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = AdapterByName("nonexistent")
	}
}

func BenchmarkAdaptersForPlatform(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = AdaptersForPlatform("linux")
	}
}

func BenchmarkAdapter_Info(b *testing.B) {
	adapters := allAdapters
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, a := range adapters {
			_ = a.Info()
		}
	}
}

func BenchmarkGoAdapter_Info(b *testing.B) {
	var a GoAdapter
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = a.Info()
	}
}
