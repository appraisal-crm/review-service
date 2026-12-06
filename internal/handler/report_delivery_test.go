package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/appraisal-crm/review-service/internal/middleware"
	"github.com/appraisal-crm/review-service/internal/service"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type reportDownloadService struct {
	service.AppraisalService
	called bool
}

func (s *reportDownloadService) ReportDownload(context.Context, uuid.UUID) (string, error) {
	s.called = true
	return "https://objects.example.test/report", nil
}

func TestReportDownloadChecksOwnerAndDelivery(t *testing.T) {
	owner := uuid.New()
	for _, tc := range []struct {
		name, status string
		user         uuid.UUID
		want         int
	}{
		{"owner", "report_sent", owner, http.StatusOK},
		{"different client", "report_sent", uuid.New(), http.StatusNotFound},
		{"report not delivered", "appraisal", owner, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"client_id": owner, "status": tc.status})
			}))
			defer upstream.Close()

			svc := &reportDownloadService{}
			r := chi.NewRouter()
			r.Get("/reports/{id}", newAppraisalHandler(svc).reportDownload(upstream.URL))
			req := httptest.NewRequest(http.MethodGet, "/reports/"+uuid.NewString(), nil)
			ctx := middleware.ContextWithUserID(req.Context(), tc.user)
			resp := httptest.NewRecorder()
			r.ServeHTTP(resp, req.WithContext(ctx))
			if resp.Code != tc.want || svc.called != (tc.want == http.StatusOK) {
				t.Fatalf("got HTTP %d, download called: %t", resp.Code, svc.called)
			}
		})
	}
}
