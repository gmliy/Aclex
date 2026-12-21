package response

import (
	"encoding/json"
	"net/http"
)

const (
	CodeOK              = "OK"
	CodeInvalidArgument = "INVALID_ARGUMENT"
	CodeUnauthorized    = "UNAUTHORIZED"
	CodeForbidden       = "FORBIDDEN"
	CodeNotFound        = "NOT_FOUND"
	CodeConflict        = "CONFLICT"
	CodeSSRFBlocked     = "SSRF_BLOCKED"
	CodeQuotaExceeded   = "QUOTA_EXCEEDED"
	CodeDiskFull        = "DISK_FULL"
	CodeInternalError   = "INTERNAL_ERROR"
)

type Meta struct {
	Page       int   `json:"page"`
	PageSize   int   `json:"page_size"`
	Total      int64 `json:"total"`
	TotalPages int64 `json:"total_pages"`
}

type Envelope struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
	Meta    *Meta  `json:"meta,omitempty"`
}

func JSON(w http.ResponseWriter, status int, payload Envelope) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func OK(w http.ResponseWriter, data any) {
	JSON(w, http.StatusOK, Envelope{
		Code:    CodeOK,
		Message: "success",
		Data:    data,
	})
}

func Created(w http.ResponseWriter, data any) {
	JSON(w, http.StatusCreated, Envelope{
		Code:    CodeOK,
		Message: "created",
		Data:    data,
	})
}

func Paginated(w http.ResponseWriter, data any, page, pageSize int, total int64) {
	totalPages := int64(0)
	if pageSize > 0 {
		totalPages = (total + int64(pageSize) - 1) / int64(pageSize)
	}
	JSON(w, http.StatusOK, Envelope{
		Code:    CodeOK,
		Message: "success",
		Data:    data,
		Meta: &Meta{
			Page:       page,
			PageSize:   pageSize,
			Total:      total,
			TotalPages: totalPages,
		},
	})
}

func Error(w http.ResponseWriter, status int, code, message string) {
	JSON(w, status, Envelope{
		Code:    code,
		Message: message,
	})
}
