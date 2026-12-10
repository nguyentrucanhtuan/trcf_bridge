package zk

import "time"

// DecodeTime giải mã u32 giờ của máy (helper/time.js `decode`) THẲNG vào loc — múi giờ của QUÁN.
//
// Máy chấm công không biết múi giờ, nó chỉ có một mặt đồng hồ. zkteco-js dựng `new Date(y, m, d, …)` theo giờ ĐỊA PHƯƠNG
// CỦA TIẾN TRÌNH rồi NestJS dịch lại bằng processWallClockToInstant; ở đây gộp hai bước thành một: mặt đồng hồ máy là
// mặt đồng hồ quán. Không đi qua TZ tiến trình nên lớp lỗi Gác Đỏ 12/08 (container UTC) không có chỗ xảy ra.
// Tràn thành phần (ngày 31 của tháng 30 ngày) được chuẩn hoá như `new Date` của JS (time.Date cũng chuẩn hoá).
func DecodeTime(v uint32, loc *time.Location) time.Time {
	t := int(v)
	second := t % 60
	t /= 60
	minute := t % 60
	t /= 60
	hour := t % 24
	t /= 24
	day := t%31 + 1
	t /= 31
	month := t % 12
	t /= 12
	year := t + 2000
	return time.Date(year, time.Month(month+1), day, hour, minute, second, 0, loc)
}

// EncodeTime mã hoá MẶT ĐỒNG HỒ của t (các thành phần theo t.Location()) thành u32 (helper/time.js `encode`). Nơi gọi
// truyền `now.In(locQuán)` — không bao giờ một mốc theo TZ tiến trình.
func EncodeTime(t time.Time) uint32 {
	days := (t.Year()%100)*12*31 + (int(t.Month())-1)*31 + t.Day() - 1
	secs := days*24*60*60 + (t.Hour()*60+t.Minute())*60 + t.Second()
	return uint32(secs) //nolint:gosec // năm%100 ≤ 99 ⇒ ≤ ~3,2e9 < 2^32
}

// WallLayout là định dạng mặt đồng hồ hiển thị (`toLocaleString('sv-SE')` / storeClockString của NestJS).
const WallLayout = "2006-01-02 15:04:05"
