package report

import (
	"context"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func BenchmarkReportBuild(b *testing.B) {
	idx, err := index.BuildWithOptionsContext(context.Background(), "../index/testdata/sample", index.BuildOptions{})
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Build(ctx, idx, nil); err != nil {
			b.Fatal(err)
		}
	}
}
