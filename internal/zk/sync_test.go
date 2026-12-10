package zk

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// Gói zk là BẢN CHÉP của trcf_erp_backend_golang/internal/zk (client ZK đã chạy với máy thật + máy giả zkfake): Bridge là
// module Go riêng nên không import được gói `internal` của backend. Test này giữ hai bản không lệch — sửa ở backend trước
// rồi chép sang (cp …/internal/zk/{client,packet,records,tcp,udp,time,errors,wire}.go + zkfake/zkfake.go, đổi đường import
// của zkfake). Chạy trong checkout umbrella (hai repo cạnh nhau); đứng riêng thì bỏ qua.
func TestSameAsBackend(t *testing.T) {
	src := filepath.Join("..", "..", "..", "trcf_erp_backend_golang", "internal", "zk")
	if _, err := os.Stat(src); err != nil {
		t.Skipf("không có backend cạnh bên (%s) — bỏ qua so bản chép", src)
	}
	files := []string{"client.go", "packet.go", "records.go", "tcp.go", "udp.go", "time.go", "errors.go", "wire.go", filepath.Join("zkfake", "zkfake.go")}
	for _, f := range files {
		want, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatalf("đọc bản backend %s: %v", f, err)
		}
		got, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("đọc bản chép %s: %v", f, err)
		}
		// Chỗ khác DUY NHẤT được phép: đường import gói zk trong zkfake.
		want = bytes.ReplaceAll(want, []byte("github.com/nguyentrucanhtuan/trcf_erp_backend_golang/internal/zk"),
			[]byte("github.com/nguyentrucanhtuan/trcf_bridge/internal/zk"))
		if !bytes.Equal(want, got) {
			t.Errorf("%s lệch bản backend %s — chép lại từ backend", f, filepath.Join(src, f))
		}
	}
}
