# TRCF Bridge

Chương trình nhỏ chạy nền trên **máy tại quầy**, ngoài Docker. Là **cầu nối giữa TRCF ERP và
các thiết bị vật lý cắm ở quầy**.

Hôm nay nó làm đúng một việc: nhận byte ESC/POS từ ERP rồi ghi ra máy in nhiệt (USB hoặc LAN),
cắt giấy, mở ngăn kéo tiền. Về sau những thiết bị chỉ với tới được từ trong quán — máy chấm công,
màn hình khách trên máy tính bảng, cân điện tử — cũng đi qua đây, nhất là khi ERP chuyển lên cloud
và không còn nằm cùng mạng LAN với thiết bị.

> **Đổi tên (2026-08-06):** trước đây gọi là `trcf_print_agent`, binary `trcf-print-agent`,
> đường gọi backend `/print-agent/*`. Đổi thành `trcf_bridge` vì tên cũ mô tả *một việc*,
> trong khi vai của nó là *một chỗ đứng* — thêm loại thiết bị mới thì tên cũ sẽ sai.
> Đường cũ **đã gỡ hẳn, không giữ lớp tương thích nào**: lúc đổi tên chưa quán nào ghép nối
> (tất cả đang in qua LAN) nên không có bản cài ngoài kia để đỡ. Script cài vẫn dọn giúp
> dấu vết bản cũ nếu máy từng cài mà bỏ đó.

PRD: [`prd-46-print-agent-2026-08-02`](../_bmad-output/planning-artifacts/prds/prd-46-print-agent-2026-08-02/prd.md) · Nền nghiên cứu: [báo cáo kỹ thuật](../_bmad-output/planning-artifacts/research/technical-in-hoa-don-may-in-nhiet-usb-docker-research-2026-08-02.md)

**Trạng thái:** Linux xong (`list` / `test` / `pair` / `run`), đã nối được với ERP (backend 047-B) và một máy tính cầm được nhiều máy in (047-D). **Android xong (047-G)**: app trong [`android/`](android/README.md) cho máy POS iMin, dùng CHUNG lõi `internal/core` qua gomobile, kiêm màn bán hàng và màn khách trên màn phụ. Windows là đợt sau. `list` và `test` chạy được **không cần ERP**, để kiểm tra máy in thật ngay lúc lắp.

## Nguyên tắc: cầu nối phải ngu

Nó **không** render bill, **không** biết nghiệp vụ, **không** chạm DB, **không** nhận kết nối vào, **không** có UI.

Byte ESC/POS do backend dựng. Agent chỉ nhận buffer → ghi ra cổng → báo kết quả.

Agent nằm ở máy khách hàng, mỗi lần cập nhật là một lần phải đi từng quán. Agent càng ngu thì càng không phải cập nhật — đổi mẫu bill, thêm logo, đổi cách chia phiếu bếp đều chỉ là deploy backend.

Ngoại lệ duy nhất là gói [`internal/escpos`](internal/escpos/escpos.go): đúng lượng lệnh tối thiểu để **tự in thử được khi chưa có backend**.

## Dùng

### 1. Xem máy in nào đang cắm

```bash
trcf-bridge list
```

```
Thấy 2 máy in:

  [1] Printer POS-80 · EPSON · SN 1C79EC420000 (/dev/usb/lp0)
      mã thiết bị: 0483:5743
  [2] 4BARCODE 3B-300B · TSPL2 · SN 00270A9D5193 (/dev/usb/lp1)
      mã thiết bị: 1fc9:2016
```

Cột giữa là **ngôn ngữ lệnh** — `EPSON`/`ESC/POS` là máy in bill, `TSPL2`/`ZPL` là máy in tem. Hai thứ tiếng này **không thay thế nhau được**: gửi nhầm thì một bên nhả giấy trắng, bên kia in ra chữ lệnh.

> Đọc từ chuỗi `ieee1284_id` do máy tự khai, **không** từ tên sản phẩm USB — tên USB hay láo. Ở một quán thật, máy in TEM tự xưng là `Printer-80` (nghe hệt máy bill 80mm) còn máy bill thật mang tên vô nghĩa `USB Printer Port`.

Không thấy gì thì nó tự chỉ ra cách chẩn đoán (`lsmod | grep usblp`, `lsusb`).

### 2. In thử — không cần ERP

```bash
trcf-bridge test --device /dev/usb/lp0 --drawer
```

Máy chỉ có **một** máy in thì bỏ luôn `--device`, agent tự chọn. Máy in LAN thì `--net 192.168.1.60:9100`.

Tờ giấy in ra trả lời **bốn** câu trong một lần nhìn:

| Nhìn gì | Kết luận |
|---|---|
| Có chữ ra không | máy in nhận byte |
| Giấy có **đứt rời** không | lệnh cắt chạy đúng |
| Dòng *"Tiếng Việt CÓ dấu"* ra chữ hay ra rác | máy in có bảng mã tiếng Việt không → nếu rác thì backend phải in chữ dưới dạng **ảnh** |
| Hàng `...<-32` / `...<-48` có xuống dòng không | khổ giấy 58mm hay 80mm |

Két không bật thì đổi chân RJ11: `--drawer-pin 1` (mặc định 0 = chân 2, đa số két ở VN dùng chân này).

### 3. Ghép với ERP

```bash
sudo trcf-bridge pair --server http://192.168.1.50 --code 123456
```

Thiếu cờ nào nó hỏi ngay tại chỗ. Nó **in thử trước khi ghép** — máy in chưa in được thì dừng luôn, không tạo bản ghi rác bên ERP.

Xong thì tự lưu `/etc/trcf-bridge/config.json` (quyền 600 vì chứa token) và cài dịch vụ nền.

**Máy tính cắm nhiều máy in** thì chạy `pair` thêm lần nữa với mã của máy in kia:

```bash
sudo trcf-bridge pair --server http://192.168.1.50 --code 654321 --device /dev/usb/lp1
sudo systemctl restart trcf-bridge
```

Lần thứ hai **không** đẻ ra token mới: agent gửi kèm token đang có, ERP gắn thêm máy in vào chính máy quầy này. Vẫn **một** tiến trình, **một** dịch vụ nền, **một** tệp cấu hình cho tất cả máy in.

### 4. Chạy nền

`pair` đã cài systemd unit rồi. Xem nhật ký:

```bash
journalctl -u trcf-bridge -f
```

## Máy in tự cố định theo danh tính

`/dev/usb/lp0` **không ổn định**: nhân Linux cấp số theo thứ tự tìm thấy, nên rút cắm lại hoặc chỉ đơn giản là khởi động máy cũng làm `lp0` và `lp1` đổi chỗ cho nhau.

**Agent tự xử lý chuyện này** — không cần udev, không cần làm gì thêm.

Lúc ghép nối, agent đọc **danh tính** của thiết bị và lưu cùng cấu hình:

```jsonc
"printer": {
  "kind": "usb",
  "target": "/dev/usb/lp0",          // chỗ nó nằm hôm đó — chỉ là gợi ý
  "identity": {                       // CHIẾC MÁY đó là ai — bền vững
    "serial": "1C79EC420000",
    "cmd": "EPSON",
    "ids": "0483:5743",
    "usb_path": "1-3",
    "model": "POS-80"
  }
}
```

Rồi **trước MỖI lệnh in**, agent quét lại `/dev/usb/lp*` và tìm đúng chiếc máy đó — hôm nay nó ở `lp0` hay `lp7` đều in đúng.

Ba nhánh, nhánh nào cũng rõ ràng:

| Kết quả dò | Agent làm gì |
|---|---|
| khớp đúng 1 | ghi vào đó |
| **khớp 0** | **báo hỏng lệnh in kèm tên máy** — tuyệt đối không ghi bừa vào máy còn lại |
| **khớp ≥2** | từ chối, đòi chọn lại bên ERP |

> Vì sao nhánh "khớp 0" quan trọng: trước đây agent ghi mù vào đường dẫn cũ, nên khi hai máy đổi chỗ thì lệnh in **tem** (TSPL2) chảy vào **máy bill** (ESC/POS) và máy bill in ra nguyên văn chữ lệnh — một tờ giấy đầy `SIZE`, `GAP`, `TEXT`, `PRINT 1`. Nay nó báo lỗi thay vì tốn giấy.

**Máy in không khai số sê-ri** vẫn dùng được: agent rơi về khoá lùi `idVendor:idProduct` + vị trí cổng USB. Đổi cổng thì mất khớp — lúc đó chọn lại thiết bị bên ERP.

### Nâng cấp từ bản cũ

Cấu hình đời cũ chỉ có `target`. Agent bản mới **tự chữa**: đọc danh tính của thiết bị đang nằm ở đường dẫn đó rồi ghi lại — không ai phải gõ gì. Nếu đường dẫn cũ **không còn thiết bị nào** thì agent **không đoán**: nó báo lỗi rõ và chờ người chọn lại.

`target` được **giữ nguyên** trong cấu hình, nên bản binary cũ vẫn đọc được cấu hình mới — hạ cấp binary là đường lùi đủ.

### Nhiều máy in ERP trên một máy vật lý

Hợp lệ và được hỗ trợ: một máy POS-80 có thể vừa là "Bill quầy" vừa là "Phiếu bếp". Ghép hai lần với hai mã, cùng `--device` — hoặc **chọn thẳng trên web** (xem mục dưới), không cần ra quầy.

Agent gom chúng vào **một hàng đợi dùng chung** (vì `usblp` chỉ cho một tiến trình mở thiết bị tại một thời điểm), nên hai lệnh in bắn cùng lúc sẽ ra giấy nối tiếp thay vì một cái ăn `EBUSY`.

> ⚠️ Đánh đổi phải nói trước với chủ quán: gộp hai vai trò vào một máy thì **kẹt giấy chặn cả hai**. Đó là vật lý, không phải phần mềm. Hai máy in khác nhau vẫn chạy độc lập hoàn toàn.

### Chọn máy in trên web

Không phải SSH vào quán nữa. Mỗi 30 giây agent gửi lên ERP **danh sách máy in đang cắm**; ở màn **Máy in** → menu thao tác → **Chọn máy in vật lý**, quản lý chọn chiếc nào ăn lệnh in nào.

```
Trình duyệt ──▶ ERP ◀── (agent gọi ra) ── trcf_bridge ──▶ /dev/usb/lpN
```

Chiều gọi vẫn chỉ có một: **agent gọi ra, ERP không bao giờ gọi vào**. Không mở cổng ở quán, không IP tĩnh. Đổi lại, danh sách trên web **trễ tối đa một nhịp** (30 giây) — cắm máy in mới thì chờ chút rồi tải lại trang.

Sau khi bấm Lưu, agent thấy bản gán đổi ở nhịp kế, tải về, ghi vào `config.json` rồi **tự nạp lại** — không phải khởi động lại dịch vụ. Lệnh in đang chạy dở được in nốt trước khi nạp lại.

Ba điều agent **từ chối làm**, và đều có lý do:

| Tình huống | Hành vi |
|---|---|
| Vai trò in không khớp loại máy (gán máy tem cho bill) | **chặn cứng**, không có nút ghi đè — đó chính là tờ giấy đầy chữ lệnh |
| ERP trả danh sách gán **rỗng** | **giữ nguyên** cấu hình đang chạy + kêu to. Xoá nhầm là cả quán ngừng in mà agent vẫn báo xanh |
| Khoá thiết bị không đọc được | giữ mục cũ, ghi nhật ký — không dựng bừa một mục hỏng |

Máy quầy đang tắt vẫn lưu được: ERP nói *"đã lưu, sẽ áp dụng khi máy quầy online"* chứ không nói *"xong"*.

> Agent bản cũ (trước 047f) không biết gửi danh sách này. Màn Máy in sẽ gắn nhãn **"chương trình in cần cập nhật"** — cũng là danh sách quán còn phải nâng cấp.

### Khi nào vẫn cần udev

Gần như không. Chỉ khi máy in **vừa không khai sê-ri, vừa hay bị đổi cổng USB** — lúc đó dán tên cố định theo cổng:

```bash
sudo tee /etc/udev/rules.d/99-trcf-printer.rules > /dev/null <<'EOF'
SUBSYSTEM=="usbmisc", SUBSYSTEMS=="usb", ATTRS{serial}=="1C79EC420000", SYMLINK+="trcf-bill", MODE="0660", GROUP="lp"
EOF
sudo udevadm control --reload-rules && sudo udevadm trigger
sudo udevadm test $(udevadm info -q path -n /dev/usb/lp0)   # kiểm, không cần khởi động lại
```

## Bố cục

```
cmd/agent/           vỏ Linux: 4 lệnh list · test · pair · run (run chỉ gọi core.Run)
internal/core/       VÒNG CHẠY DÙNG CHUNG mọi nền tảng: long-poll, hàng đợi theo thiết bị,
                     heartbeat, đồng bộ bản gán + nạp lại, tự chữa cấu hình đời cũ
internal/printer/    interface Write([]byte) — usb (dùng chung) · net · USBBackend theo nền tảng
internal/escpos/     trang in thử + cắt giấy + đá két (KHÔNG dựng bill)
internal/config/     config.json (server_url, token, printers[], drawer_pin)
internal/transport/  long-poll + báo kết quả + heartbeat
internal/attendance/ việc CHẤM CÔNG: 3 thao tác với máy ZKTeco (thử kết nối · đọc log · ghi giờ)
internal/zk/         BẢN CHÉP client ZK của backend Go (+ zkfake) — `sync_test.go` giữ hai bản không lệch
internal/pair/       đổi mã 6 số lấy token
internal/service/    cài systemd unit
```

Toàn bộ khác biệt USB/LAN/Windows/Linux/Android gói trong **hai interface**:

```go
type Printer interface{ Write([]byte) error }

// Phần DUY NHẤT của đường USB phụ thuộc hệ điều hành.
type USBBackend interface {
	Discover() ([]Found, error)               // máy in đang cắm + danh tính
	Open(path string) (io.WriteCloser, error) // luồng ghi CHẶN tới một máy
}
```

Linux tự đăng ký `USBBackend` (`/dev/usb/lp*` + sysfs). Android cắm bản của nó qua
`printer.SetUSBBackend`. Phân giải danh tính trước mỗi lần in, hai mốc chờ 15s + 45s, cờ
`Delivered` và luật "0 khớp thì không ghi bừa" nằm phía trên interface này, nên **mọi nền
tảng dùng chung**, không nền tảng nào tự viết lại.

## Build

```bash
go test ./...
GOOS=linux GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w -X main.version=v0.1.0" \
  -o dist/trcf-bridge-linux-amd64 ./cmd/agent
```

Ra một file ~6 MB, không cần runtime, không cần cài kèm gì.

## Giao thức với ERP

Agent **gọi ra**, ERP không gọi vào → máy quầy không mở cổng, không cần IP tĩnh, xuyên NAT. Khi backend dời lên cloud thì không phải đổi gì ở quán.

```
POST /bridge/pair                  {code, hostname, os, printer_desc, version}
     [Authorization: Bearer <token cũ>]  → {token, printer_id, printer_name}
     ↑ gửi kèm token đang có = GẮN THÊM máy in vào máy quầy này, trả lại token cũ
GET  /bridge/jobs/next?wait=25     → 200 {job_id, printer_id, format, data(base64)} | 204
POST /bridge/jobs/{id}/result      {ok, error?}
POST /bridge/heartbeat             {version, printers:[{printer_id, port_ok, last_err}]}
                                          mỗi 30s
```

### Việc chấm công (048 delta bridge-chuyen-tiep, chỉ backend Go)

ERP trên VPS không với tới máy chấm công trong mạng quán; máy quầy chạy cầu nối thì với tới. Máy chấm
công nào được gắn với một Bridge ở form máy chấm công thì bốn thao tác (thử kết nối, đồng bộ, chỉnh giờ,
nhân viên tự đồng bộ) đi qua Bridge đó; máy không gắn thì server vẫn gọi thẳng như trước.

```
mọi request lên ERP mang  X-TRCF-Bridge-Caps: attendance      ← khả năng TỰ KHAI (không so phiên bản)
GET  /bridge/jobs/next?wait=25 → 200 {job_id, kind:"attendance",
                                      attendance:{op, host, port, timeout, budget_ms, wall?}}
POST /bridge/attendance-jobs/{id}/result   (Content-Encoding: gzip, trần 16 MiB sau giải nén)
     {ok, error?:{kind,message,code,…}, device_time?, clock_age_ms?,
      user_count?, log_count?, serial?, device_name?, firmware?, platform?,   ← op=test
      logs?:[[mã NV, "2006-01-02 15:04:05"], …],                             ← op=read
      time_set?}                                                             ← op=set_time
```

- **Chung long-poll với việc in, phân biệt bằng `kind`** (việc in không mang `kind`). ERP chỉ giao việc
  chấm công cho chính lượt poll có header khả năng — Bridge bản cũ không bao giờ nhận, vẫn in bình thường;
  form máy chấm công cảnh báo "Bridge cần cập nhật".
- **Chạy song song với in:** mỗi việc chấm công một goroutine (trần 4 việc cùng lúc) trên ctx gốc — nạp lại
  bản gán máy in không cắt ngang lượt đọc log. Đọc 50.000 log không chặn tờ bill kế tiếp.
- **Cầu nối vẫn ngu:** chỉ 3 thao tác máy. Giờ máy và log trả dạng MẶT ĐỒNG HỒ — ERP giải mã theo múi giờ
  quán, tính lệch giờ với `clock_age_ms` (không cần đồng hồ máy quầy đúng); set_time đặt `wall` (ERP dựng
  lúc giao việc) + thời gian từ lúc nhận. Lỗi gửi dạng `zk.WireError` để ERP ra đúng câu chẩn đoán như khi
  tự gọi máy. Ghép cặp vào/ra, chống trùng, đối chiếu bản sửa tay ở ERP.
- **Hạn:** làm trong `budget_ms` (ERP tính từ `timeout` của máy); ERP chờ thêm 10 s rồi bỏ kết quả muộn
  (vẫn trả 200, không ghi gì). Báo kết quả thử lại 4 lượt / 12 s như kết quả in.
- Máy đặt khoá liên lạc (comm key ≠ 0) bị ERP chặn trước khi giao — Bridge không bao giờ cầm mật khẩu máy.

Gói `internal/zk` là bản chép từ `trcf_erp_backend_golang/internal/zk`: sửa ở backend trước rồi chép sang;
`go test ./internal/zk/` trong checkout umbrella báo đỏ khi hai bản lệch. Phát hành: ảnh `:latest` (Linux) +
build lại `trcfcore.aar` rồi app Android (`android/build-core.sh`).

Cần thêm route `/bridge/*` → backend trong Caddyfile của [`trcf_deploy`](../trcf_deploy/Caddyfile).

## Khi nào KHÔNG cần agent

**Máy in có cổng LAN thì không cần.** Cắm dây mạng, đặt IP tĩnh, backend in thẳng cổng 9100 — quán cài 0 thứ.

Agent chỉ dành cho máy in mà backend không với tới: máy thuần USB, máy khác VLAN, hoặc khi backend chạy trên cloud (lúc đó là tất cả).

**Việc đầu tiên khi khảo sát quán: lật máy in lên đếm cổng.**
