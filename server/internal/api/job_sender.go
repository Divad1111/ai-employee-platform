package api

import (
	"net/http"

	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/collector"
)

func (d Deps) handleJobSender(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if d.Employees == nil {
		writeErr(w, 503, "员工服务未启用")
		return
	}
	ctx := r.Context()
	e, err := d.Employees.Get(ctx, r.PathValue("id"))
	if err != nil || e == nil {
		writeErr(w, 404, "数字员工不存在")
		return
	}
	if e.OwnerUserID != sess.UserID || sess.UserID == "" {
		writeErr(w, 403, "只有数字员工所有者可以设置任务私聊发件人")
		return
	}
	var status collector.JobSenderStatus
	if r.Method == http.MethodPut {
		var in collector.JobSender
		if !decodeCollector(w, r, &in) {
			return
		}
		status, err = d.Collector.SetJobSender(ctx, sess.UserID, e.ID, in)
		if err == nil {
			d.auditUser(r, sess, "feishu.job_sender", map[string]string{"employee_id": e.ID, "sender": status.Sender})
		}
	} else {
		status, err = d.Collector.JobSenderStatus(ctx, sess.UserID, e.ID)
	}
	if err != nil {
		collectorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}
