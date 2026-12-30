package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestQualityLabLoadShed(t *testing.T) {
	was := common.QualityLab
	common.QualityLab = true
	t.Cleanup(func() { common.QualityLab = was })
	marker := filepath.Join(t.TempDir(), "pressure")
	t.Setenv("QUALITY_PRESSURE_PATH", marker)
	require.NoError(t, os.WriteFile(marker, nil, 0600))
	for _, action := range []string{"short-history", "short-replay"} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/lab", strings.NewReader("{}"))
		c.Request.Header.Set("Content-Type", "application/json")
		PoolAdmin(action)(c)
		require.Equal(t, http.StatusTooManyRequests, w.Code)
		require.Equal(t, "60", w.Header().Get("Retry-After"))
		require.Contains(t, w.Body.String(), "report_busy")
	}
}

func TestQualityLabOneHeavyReplay(t *testing.T) {
	slot := make(chan struct{}, 1)
	makeContext := func() (*gin.Context, *httptest.ResponseRecorder) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/lab", nil)
		return c, w
	}
	c, first := makeContext()
	runPoolReport(c, slot, func(ctx context.Context) (any, error) {
		_, bounded := ctx.Deadline()
		require.True(t, bounded)
		other, second := makeContext()
		runPoolReport(other, slot, func(context.Context) (any, error) { t.Fatal("overlapping replay"); return nil, nil })
		require.Equal(t, http.StatusTooManyRequests, second.Code)
		require.Equal(t, "1", second.Header().Get("Retry-After"))
		return 1, nil
	})
	require.Equal(t, http.StatusOK, first.Code)
	require.Empty(t, slot)
}
