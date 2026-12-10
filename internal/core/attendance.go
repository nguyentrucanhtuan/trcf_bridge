package core

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nguyentrucanhtuan/trcf_bridge/internal/attendance"
	"github.com/nguyentrucanhtuan/trcf_bridge/internal/transport"
	"github.com/nguyentrucanhtuan/trcf_bridge/internal/zk"
)

// maxAttendanceJobs — trần việc chấm công chạy cùng lúc. Một quán thường có một hai máy
// chấm công; trần chỉ để ERP lỗi (hay bị chiếm) không thể bắt máy quầy mở hàng trăm kết
// nối ZK cùng lúc.
const maxAttendanceJobs = 4

// attendanceRunner chạy việc chấm công (048 delta bridge-chuyen-tiep) SONG SONG với việc
// in: mỗi việc một goroutine, tối đa maxAttendanceJobs cùng lúc, trên ctx gốc của Run.
type attendanceRunner struct {
	ctx    context.Context
	client attendanceReporter
	slots  chan struct{}
	wg     sync.WaitGroup
	// exec — attendance.Execute (test thay bằng bản panic để kiểm recover).
	exec func(ctx context.Context, task attendance.Task, received time.Time) attendance.Result
}

// attendanceReporter — phần client cần cho việc chấm công (test thay bằng bản giả).
type attendanceReporter interface {
	ReportAttendance(ctx context.Context, jobID int64, res attendance.Result) error
}

func newAttendanceRunner(ctx context.Context, client attendanceReporter) *attendanceRunner {
	return &attendanceRunner{ctx: ctx, client: client, slots: make(chan struct{}, maxAttendanceJobs), exec: attendance.Execute}
}

// dispatch nhận việc rồi trả ngay — vòng hỏi việc đi tiếp, không chờ máy chấm công.
func (a *attendanceRunner) dispatch(job *transport.Job) {
	received := time.Now()
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		if job.Attendance == nil {
			a.report(job.ID, attendance.Result{Error: zk.EncodeError(fmt.Errorf("ERP giao việc chấm công %d không kèm nội dung", job.ID))})
			return
		}
		task := *job.Attendance
		// Hết chỗ thì chờ — nhưng không quá hạn của việc: tới hạn mà vẫn chưa tới lượt thì
		// báo bận để người chờ ở ERP biết lý do thay vì nhận "Bridge không trả kết quả".
		budget := time.Duration(task.BudgetMS) * time.Millisecond
		wait := time.NewTimer(max(budget, time.Second))
		defer wait.Stop()
		select {
		case a.slots <- struct{}{}:
		case <-wait.C:
			a.report(job.ID, attendance.Result{Error: zk.EncodeError(fmt.Errorf("cầu nối đang bận %d việc chấm công khác — thử lại sau ít phút", maxAttendanceJobs))})
			return
		case <-a.ctx.Done():
			return
		}
		defer func() { <-a.slots }()
		logf("job %d: chấm công %s %s:%d", job.ID, task.Op, task.Host, task.Port)
		res := a.run(job.ID, task, received)
		switch {
		case res.OK && task.Op == attendance.OpRead:
			logf("job %d: chấm công %s xong (%d log)", job.ID, task.Op, len(res.Logs))
		case res.OK:
			logf("job %d: chấm công %s xong", job.ID, task.Op)
		default:
			logf("job %d: chấm công %s LỖI %s", job.ID, task.Op, res.Error.Message)
		}
		a.report(job.ID, res)
	}()
}

// run chạy việc và đỡ panic (lỗi lạ trong bộ đọc gói zk): một gói hỏng từ máy chấm công không được giết cả tiến
// trình — cầu nối còn phải in (tiêu chí 10). Việc panic báo hỏng về ERP như mọi lỗi máy.
func (a *attendanceRunner) run(jobID int64, task attendance.Task, received time.Time) (res attendance.Result) {
	defer func() {
		if r := recover(); r != nil {
			logf("job %d: chấm công %s PANIC %v — báo hỏng, cầu nối chạy tiếp", jobID, task.Op, r)
			res = attendance.Result{Error: zk.EncodeError(fmt.Errorf("cầu nối gặp lỗi lạ khi làm việc chấm công: %v", r))}
		}
	}()
	return a.exec(a.ctx, task, received)
}

func (a *attendanceRunner) report(jobID int64, res attendance.Result) {
	if err := a.client.ReportAttendance(a.ctx, jobID, res); err != nil {
		logf("job %d: KHÔNG báo được kết quả chấm công về ERP: %v", jobID, err)
	}
}

// wait chờ các việc chấm công đang chạy xong (mỗi việc có hạn riêng) khi Run dừng.
func (a *attendanceRunner) wait() { a.wg.Wait() }
