package operations

import (
	"encoding/base64"
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/platform/objectstore"
)

// Measure envelope overhead against the actual encoder. No need to allocate a
// 64 MiB object for each boundary case.
func TestCSVCapacityUsesTheStoredEnvelope(t *testing.T) {
	s := Service{EncryptionKey: "local-test-0123456789abcdef0123456789abcdef"}
	stored, err := s.seal([]byte{})
	if err != nil {
		t.Fatal(err)
	}
	overhead := base64.RawURLEncoding.DecodedLen(len(stored))
	size := func(n int) int { return base64.RawURLEncoding.EncodedLen(overhead + base64.StdEncoding.EncodedLen(n)) }
	for _, n := range []int{1, 2, 3, 68, 512, 1001} {
		coded, err := s.seal(make([]byte, n))
		if err != nil || len(coded) != size(n) {
			t.Fatalf("unexpected format at %d", n)
		}
	}
	if size(MaxExportBytes) > objectstore.MaxObjectBytes || size(MaxExportBytes+1) <= objectstore.MaxObjectBytes {
		t.Fatal("capacity does not match storage")
	}
}
