package handler

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/appraisal-crm/review-service/internal/middleware"
	"github.com/google/uuid"
)

type confirmReportDTO struct {
	Key string `json:"s3_key"`
}

// ConfirmReport godoc
// @Summary Attach a report after verifying that its bytes were uploaded
// @Tags appraisals
// @Accept json
// @Security BearerAuth
// @Param id path string true "Appraisal ID"
// @Param body body confirmReportDTO true "Uploaded object key"
// @Success 204
// @Failure 422 {object} errorResponse
// @Router /appraisals/{id}/report/confirm [post]
func (h *appraisalHandler) ConfirmReport(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var input confirmReportDTO
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input); err != nil || input.Key == "" {
		respondError(w, http.StatusBadRequest, "invalid report key")
		return
	}
	if err := h.svc.ConfirmReport(r.Context(), id, input.Key); err != nil {
		writeServiceError(w, err, "failed to confirm report")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type downloadResponse struct {
	URL string `json:"url"`
}

// reportDownload godoc
// @Summary Get a short-lived URL for the current client's delivered report
// @Tags appraisals
// @Produce json
// @Security BearerAuth
// @Param id path string true "Request ID"
// @Success 200 {object} downloadResponse
// @Failure 404 {object} errorResponse
// @Router /reports/{id} [get]
func (h *appraisalHandler) reportDownload(requestServiceURL string) http.HandlerFunc {
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseID(w, r)
		if !ok {
			return
		}
		userID, ok := middleware.UserIDFromContext(r.Context())
		if !ok {
			respondError(w, http.StatusUnauthorized, "unauthorized")
			return
		}

		// request-service owns the request and its client assignment.
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet,
			strings.TrimRight(requestServiceURL, "/")+"/requests/"+id.String(), nil)
		if err != nil {
			respondError(w, http.StatusBadGateway, "failed to verify request owner")
			return
		}
		req.Header.Set("Authorization", r.Header.Get("Authorization"))
		res, err := client.Do(req)
		if err != nil {
			respondError(w, http.StatusBadGateway, "failed to verify request owner")
			return
		}
		defer res.Body.Close()
		if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusForbidden {
			respondError(w, http.StatusNotFound, "report not found")
			return
		}
		var request struct {
			ClientID uuid.UUID `json:"client_id"`
			Status   string    `json:"status"`
		}
		if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&request) != nil {
			respondError(w, http.StatusBadGateway, "failed to verify request owner")
			return
		}
		if request.ClientID != userID || (request.Status != "report_sent" && request.Status != "closed") {
			respondError(w, http.StatusNotFound, "report not found")
			return
		}

		url, err := h.svc.ReportDownload(r.Context(), id)
		if err != nil {
			writeServiceError(w, err, "failed to download report")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		respondJSON(w, http.StatusOK, downloadResponse{URL: url})
	}
}
