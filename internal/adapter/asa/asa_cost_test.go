package asa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
)

// TestASAAdCostReportReadRetryable 校验只读花费报表的 unexpected EOF 可重试，写操作和其他错误不进入该分支。
func TestASAAdCostReportReadRetryable(t *testing.T) {
	if !isASAAdCostReportReadRetryable("reports/campaigns/1/adgroups/2/keywords", fmt.Errorf("wrapped: %w", io.ErrUnexpectedEOF)) {
		t.Fatal("expected truncated Apple Ads cost report response to be retryable")
	}
	if isASAAdCostReportReadRetryable("campaigns/1", io.ErrUnexpectedEOF) {
		t.Fatal("did not expect write operation to be retryable")
	}
	if isASAAdCostReportReadRetryable("reports/campaigns", errors.New("unexpected EOF")) {
		t.Fatal("did not expect text-only EOF message to bypass errors.Is")
	}
}

// TestASAAdCostReportRetryDelay 校验花费报表重试退避时间不为负数并按次数递增。
func TestASAAdCostReportRetryDelay(t *testing.T) {
	if got, want := asaAdCostReportRetryDelay(-1), time.Second; got != want {
		t.Fatalf("negative retry attempt delay = %s, want %s", got, want)
	}
	if got, want := asaAdCostReportRetryDelay(1), 2*time.Second; got != want {
		t.Fatalf("retry attempt delay = %s, want %s", got, want)
	}
}

// TestASAReadOnlyQueryRetryable 校验广告组等只读 query 接口的临时错误会重试，写接口和永久错误不会重试。
func TestASAReadOnlyQueryRetryable(t *testing.T) {
	transient := &adapter.AdPlatformError{Code: "PLATFORM_ERROR", RawCode: "504"}
	if !isASAReadOnlyQueryPath("/v1/adgroups/query") {
		t.Fatal("expected adgroups/query to be recognized as a read-only query")
	}
	if !isASAReadOnlyQueryPath("campaigns/find") {
		t.Fatal("expected campaigns/find to be recognized as a read-only query")
	}
	if !isASAReadRequestRetryable("adgroups/query", transient) {
		t.Fatal("expected HTTP 504 for adgroups/query to be retryable")
	}
	if !isASAReadRequestRetryable("adgroups/query", &adapter.AdPlatformError{Code: "TOO_MANY_REQUESTS"}) {
		t.Fatal("expected successful HTTP response carrying TOO_MANY_REQUESTS to be retryable")
	}
	if isASAReadRequestRetryable("campaigns/123", transient) {
		t.Fatal("did not expect detail/write path to be retryable")
	}
	if isASAReadRequestRetryable("adgroups/query", &adapter.AdPlatformError{Code: "UNAUTHORIZED", RawCode: "401"}) {
		t.Fatal("did not expect HTTP 401 to be retryable")
	}
}

// TestASAReadRequestRetryDelay 校验只读查询重试优先遵循 Retry-After，并限制等待上限和退避次数。
func TestASAReadRequestRetryDelay(t *testing.T) {
	if got, want := asaReadRequestRetryDelay(http.Header{"Retry-After": []string{"4"}}, 0, time.Now()), 4*time.Second; got != want {
		t.Fatalf("Retry-After delay = %s, want %s", got, want)
	}
	if got, want := asaReadRequestRetryDelay(http.Header{}, 1, time.Now()), 4*time.Second; got != want {
		t.Fatalf("backoff delay = %s, want %s", got, want)
	}
	if got, want := asaReadRequestRetryDelay(http.Header{"Retry-After": []string{"999"}}, 0, time.Now()), time.Duration(consts.ASAReadRequestRetryMaxWaitSeconds)*time.Second; got != want {
		t.Fatalf("bounded Retry-After delay = %s, want %s", got, want)
	}
}

// TestAppendASAReportByAppSplitsRawRows 校验账号级 Apple 原始报表按应用拆分且不重复保存多应用原始行。
func TestAppendASAReportByAppSplitsRawRows(t *testing.T) {
	report := &adapter.CostReport{
		ReportKey: "reports/campaigns#offset=0",
		RawJSON:   json.RawMessage(`{"data":{"reportingDataResponse":{"row":[{"metadata":{"app":{"adamId":1002},"campaignId":2}},{"metadata":{"app":{"adamId":1001},"campaignId":1}}]}}}`),
		Records: []*adapter.CostRecord{
			{AppId: "1001", CampaignId: "1"},
			{AppId: "1002", CampaignId: "2"},
		},
	}

	reports := appendASAReportByApp(nil, report)
	if len(reports) != 2 {
		t.Fatalf("split report count = %d, want 2", len(reports))
	}
	if reports[0].AppId != "1001" || reports[1].AppId != "1002" {
		t.Fatalf("split report apps = [%s %s], want [1001 1002]", reports[0].AppId, reports[1].AppId)
	}
	for _, scopedReport := range reports {
		rowsByApp, err := asaRawReportRowsByApp(scopedReport.RawJSON)
		if err != nil {
			t.Fatalf("asaRawReportRowsByApp() error = %v", err)
		}
		if len(rowsByApp[scopedReport.AppId]) != 1 {
			t.Fatalf("app %s raw row count = %d, want 1", scopedReport.AppId, len(rowsByApp[scopedReport.AppId]))
		}
	}
}

// TestFetchASAAdCostReportTasksRunsInParallel 验证 Apple Ads 三个花费报表层级会并行启动，并按固定层级顺序合并结果。
func TestFetchASAAdCostReportTasksRunsInParallel(t *testing.T) {
	const taskCount = 3
	started := make(chan struct{}, taskCount)
	release := make(chan struct{})
	tasks := make([]asaAdCostReportTask, 0, taskCount)
	for index, name := range []string{"campaign", "adgroup", "keyword"} {
		index, name := index, name
		tasks = append(tasks, asaAdCostReportTask{
			name: name,
			fetch: func(_ context.Context) ([]*adapter.CostReport, error) {
				started <- struct{}{}
				<-release
				return []*adapter.CostReport{{ReportKey: name + "-" + strconv.Itoa(index)}}, nil
			},
		})
	}

	resultCh := make(chan struct {
		reports []*adapter.CostReport
		err     error
	}, 1)
	go func() {
		reports, err := fetchASAAdCostReportTasks(context.Background(), tasks, 1, "2026-09-01", "2026-09-03", "UTC", false)
		resultCh <- struct {
			reports []*adapter.CostReport
			err     error
		}{reports: reports, err: err}
	}()

	deadline := time.After(time.Second)
	for index := 0; index < taskCount; index++ {
		select {
		case <-started:
		case <-deadline:
			close(release)
			t.Fatal("expected all Apple Ads report levels to start concurrently")
		}
	}
	close(release)

	result := <-resultCh
	if result.err != nil {
		t.Fatalf("fetchASAAdCostReportTasks() error = %v", result.err)
	}
	wantKeys := []string{"campaign-0", "adgroup-1", "keyword-2"}
	if len(result.reports) != len(wantKeys) {
		t.Fatalf("expected %d reports, got %d", len(wantKeys), len(result.reports))
	}
	for index, want := range wantKeys {
		if result.reports[index].ReportKey != want {
			t.Fatalf("report[%d] key = %q, want %q", index, result.reports[index].ReportKey, want)
		}
	}
}

// TestFetchASAAdCostReportTasksSerializesWhenRequested 验证单账号模式下 Apple Ads 报表层级不会同时执行。
func TestFetchASAAdCostReportTasksSerializesWhenRequested(t *testing.T) {
	firstStarted := make(chan struct{})
	secondStarted := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	tasks := []asaAdCostReportTask{
		{
			name: "campaign",
			fetch: func(_ context.Context) ([]*adapter.CostReport, error) {
				close(firstStarted)
				<-releaseFirst
				return nil, nil
			},
		},
		{
			name: "adgroup",
			fetch: func(_ context.Context) ([]*adapter.CostReport, error) {
				secondStarted <- struct{}{}
				return nil, nil
			},
		},
	}

	resultCh := make(chan error, 1)
	go func() {
		_, err := fetchASAAdCostReportTasks(context.Background(), tasks, 1, "2026-09-01", "2026-09-03", "UTC", true)
		resultCh <- err
	}()

	select {
	case <-firstStarted:
	case <-time.After(time.Second):
		t.Fatal("expected first Apple Ads report level to start")
	}
	select {
	case <-secondStarted:
		close(releaseFirst)
		t.Fatal("expected Apple Ads report levels to run serially")
	case <-time.After(50 * time.Millisecond):
	}
	close(releaseFirst)

	if err := <-resultCh; err != nil {
		t.Fatalf("fetchASAAdCostReportTasks() error = %v", err)
	}
}

// TestFetchASAAdCostReportTasksReturnsLevelError 验证报表层级失败时错误包含层级名称，并保留已完成任务返回的报表。
func TestFetchASAAdCostReportTasksReturnsLevelError(t *testing.T) {
	tasks := []asaAdCostReportTask{
		{
			name: "campaign",
			fetch: func(_ context.Context) ([]*adapter.CostReport, error) {
				return []*adapter.CostReport{{ReportKey: "campaign"}}, nil
			},
		},
		{
			name: "adgroup",
			fetch: func(_ context.Context) ([]*adapter.CostReport, error) {
				return nil, context.Canceled
			},
		},
		{
			name: "keyword",
			fetch: func(_ context.Context) ([]*adapter.CostReport, error) {
				return []*adapter.CostReport{{ReportKey: "keyword"}}, nil
			},
		},
	}

	reports, err := fetchASAAdCostReportTasks(context.Background(), tasks, 1, "2026-09-01", "2026-09-03", "UTC", false)
	if err == nil || !strings.Contains(err.Error(), "adgroup") {
		t.Fatalf("expected adgroup error, got %v", err)
	}
	if len(reports) != 2 || reports[0].ReportKey != "campaign" || reports[1].ReportKey != "keyword" {
		t.Fatalf("unexpected partial reports: %#v", reports)
	}
}

// TestFetchASAAdCostReportTasksParallelCancelsPeers 验证并发报表层级任一失败后会取消其他层级的上下文。
func TestFetchASAAdCostReportTasksParallelCancelsPeers(t *testing.T) {
	started := make(chan string, 3)
	tasks := []asaAdCostReportTask{
		{
			name: "campaign",
			fetch: func(ctx context.Context) ([]*adapter.CostReport, error) {
				started <- "campaign"
				<-ctx.Done()
				return nil, ctx.Err()
			},
		},
		{
			name: "adgroup",
			fetch: func(_ context.Context) ([]*adapter.CostReport, error) {
				started <- "adgroup"
				return nil, errors.New("adgroup failed")
			},
		},
		{
			name: "keyword",
			fetch: func(ctx context.Context) ([]*adapter.CostReport, error) {
				started <- "keyword"
				<-ctx.Done()
				return nil, ctx.Err()
			},
		},
	}

	_, err := fetchASAAdCostReportTasks(context.Background(), tasks, 1, "2026-09-01", "2026-09-03", "UTC", false)
	if err == nil || !strings.Contains(err.Error(), "adgroup") {
		t.Fatalf("expected adgroup failure, got %v", err)
	}
	seen := map[string]bool{}
	for index := 0; index < len(tasks); index++ {
		seen[<-started] = true
	}
	for _, level := range []string{"campaign", "adgroup", "keyword"} {
		if !seen[level] {
			t.Fatalf("expected %s report task to start", level)
		}
	}
}

// TestFetchASAAdCostReportTasksSerialStopsAfterLevelError 验证单账号串行同步某个报表层级失败后不会继续拉取后续层级。
func TestFetchASAAdCostReportTasksSerialStopsAfterLevelError(t *testing.T) {
	tests := []struct {
		name          string
		failedIndex   int
		wantCallCount int
	}{
		{name: "campaign", failedIndex: 0, wantCallCount: 1},
		{name: "adgroup", failedIndex: 1, wantCallCount: 2},
		{name: "keyword", failedIndex: 2, wantCallCount: 3},
	}
	levels := []string{"campaign", "adgroup", "keyword"}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			calledLevels := make([]string, 0, len(levels))
			tasks := make([]asaAdCostReportTask, 0, len(levels))
			for index, level := range levels {
				index, level := index, level
				tasks = append(tasks, asaAdCostReportTask{
					name: level,
					fetch: func(_ context.Context) ([]*adapter.CostReport, error) {
						calledLevels = append(calledLevels, level)
						if index == test.failedIndex {
							return nil, context.Canceled
						}
						return []*adapter.CostReport{{ReportKey: level}}, nil
					},
				})
			}

			reports, err := fetchASAAdCostReportTasks(context.Background(), tasks, 1, "2026-09-01", "2026-09-03", "UTC", true)
			if err == nil || !strings.Contains(err.Error(), test.name) {
				t.Fatalf("expected %s error, got %v", test.name, err)
			}
			if len(reports) != test.failedIndex {
				t.Fatalf("report count = %d, want %d: %#v", len(reports), test.failedIndex, reports)
			}
			if len(calledLevels) != test.wantCallCount {
				t.Fatalf("called levels = %v, want %d calls", calledLevels, test.wantCallCount)
			}
		})
	}
}

// TestASAAdCostReportConcurrencyLimit 验证 Apple Ads 花费报表任务不会超过进程级并发上限。
func TestASAAdCostReportConcurrencyLimit(t *testing.T) {
	taskCount := consts.ASAAdCostReportConcurrencyLimit + 2
	started := make(chan struct{}, taskCount)
	release := make(chan struct{})
	tasks := make([]asaAdCostReportTask, 0, taskCount)
	for index := 0; index < taskCount; index++ {
		tasks = append(tasks, asaAdCostReportTask{
			name: "report",
			fetch: func(_ context.Context) ([]*adapter.CostReport, error) {
				started <- struct{}{}
				<-release
				return nil, nil
			},
		})
	}

	resultCh := make(chan error, 1)
	go func() {
		_, err := fetchASAAdCostReportTasks(context.Background(), tasks, 1, "2026-09-01", "2026-09-03", "UTC", false)
		resultCh <- err
	}()

	for index := 0; index < consts.ASAAdCostReportConcurrencyLimit; index++ {
		select {
		case <-started:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("expected Apple Ads report tasks to fill the concurrency limit")
		}
	}
	select {
	case <-started:
		close(release)
		t.Fatal("Apple Ads report tasks exceeded the concurrency limit")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)

	if err := <-resultCh; err != nil {
		t.Fatalf("fetchASAAdCostReportTasks() error = %v", err)
	}
}

// TestAppleOrgTimezoneFlightKeyIsolatedByCompany 校验组织时区 singleflight 键按公司隔离：
// 代投放场景下不同公司账号共用同一 orgID 时不得合并到同一闭包，避免误用首个账号的 companyID。
func TestAppleOrgTimezoneFlightKeyIsolatedByCompany(t *testing.T) {
	keyA := appleOrgTimezoneFlightKey("ORG-1", 11)
	keyB := appleOrgTimezoneFlightKey("ORG-1", 22)
	if keyA == keyB {
		t.Fatalf("different companies sharing one orgID must not share flight key: %q == %q", keyA, keyB)
	}
	if again := appleOrgTimezoneFlightKey("ORG-1", 11); again != keyA {
		t.Fatalf("same orgID+companyID must yield stable key: %q != %q", again, keyA)
	}
	if otherOrg := appleOrgTimezoneFlightKey("ORG-2", 11); otherOrg == keyA {
		t.Fatalf("different orgID must yield different key: %q == %q", otherOrg, keyA)
	}
	if trimmed := appleOrgTimezoneFlightKey("  ORG-1  ", 11); trimmed != keyA {
		t.Fatalf("orgID should be trimmed for stable key: %q != %q", trimmed, keyA)
	}
}
