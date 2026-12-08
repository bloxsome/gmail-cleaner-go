package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/bloxsome/gmail-cleaner-go/internal/gmail"
	"github.com/bloxsome/gmail-cleaner-go/internal/models"
	"github.com/bloxsome/gmail-cleaner-go/internal/state"
)

// Compile-time checks that both *gmail.Service and *fakeGmailService satisfy GmailService.
var (
	_ GmailService = (*gmail.Service)(nil)
	_ GmailService = (*fakeGmailService)(nil)
)

type fakeGmailService struct {
	state *state.AppState

	scanEmailsCalled         bool
	scanSendersCalled        bool
	deleteBulkCalled         bool
	deleteBulkSenders        []string
	deleteSingleCalled       bool
	unreadCountResult        models.UnreadCountResult
	labelsListResult         models.LabelsListResult
	unsubscribeResult        models.UnsubscribeResult
	createLabelResult        models.CreateLabelResult
	deleteLabelResult        models.DeleteLabelResult
	archiveCalled            bool
	markReadCalled           bool
	markImportantCalled      bool
	applyLabelCalled         bool
	removeLabelCalled        bool
}

func (f *fakeGmailService) ScanEmails(_ context.Context, _ int, _ *models.Filters) {
	f.scanEmailsCalled = true
	f.state.SetScanResults([]models.ScanResult{
		{
			Domain:    "news.example.com",
			Link:      models.StrPtr("https://news.example.com/unsub"),
			Count:     12,
			Subjects:  []string{"Weekly Digest"},
			Type:      models.StrPtr("one-click"),
			Sender:    "Example News",
			Email:     "digest@news.example.com",
			FirstDate: models.StrPtr("2025-01-01"),
			LastDate:  models.StrPtr("2025-02-01"),
		},
	})
	f.state.UpdateScanStatus(func(st *models.ScanStatus) {
		st.Progress = 100
		st.Message = "Done"
		st.Done = true
		st.Error = nil
	})
}

func (f *fakeGmailService) UnsubscribeSingle(_ context.Context, domain, _ string) models.UnsubscribeResult {
	if f.unsubscribeResult.Message != "" || f.unsubscribeResult.Success {
		return f.unsubscribeResult
	}
	return models.UnsubscribeResult{Success: true, Message: "Unsubscribed", Domain: domain}
}

func (f *fakeGmailService) ScanSendersForDelete(_ context.Context, _ int, _ *models.Filters) {
	f.scanSendersCalled = true
	f.state.SetDeleteScanResults([]models.DeleteScanResult{
		{
			Email:      "promo@shop.example.com",
			Sender:     "Example Shop",
			Count:      42,
			TotalSize:  102400,
			Subjects:   []string{"50% Off Today"},
			FirstDate:  models.StrPtr("2025-01-05"),
			LastDate:   models.StrPtr("2025-02-10"),
			MessageIDs: []string{"msg-1", "msg-2", "msg-3"},
		},
	})
	f.state.UpdateDeleteScanStatus(func(st *models.ScanStatus) {
		st.Progress = 100
		st.Message = "Done"
		st.Done = true
		st.Error = nil
	})
}

func (f *fakeGmailService) DeleteEmailsBySender(_ context.Context, _ string) models.DeleteEmailsResult {
	f.deleteSingleCalled = true
	return models.DeleteEmailsResult{Success: true, Deleted: 1, Message: "Deleted"}
}

func (f *fakeGmailService) DeleteEmailsBulkBackground(_ context.Context, senders []string) {
	f.deleteBulkCalled = true
	f.deleteBulkSenders = append([]string(nil), senders...)
	f.state.UpdateDeleteBulkStatus(func(st *models.DeleteBulkStatus) {
		st.Progress = 100
		st.Message = "Moved 5 emails to Trash"
		st.Done = true
		st.Error = nil
		st.DeletedCount = 5
		st.TotalSenders = len(senders)
		st.CurrentSender = len(senders)
	})
}

func (f *fakeGmailService) GetUnreadCount(_ context.Context) models.UnreadCountResult {
	return f.unreadCountResult
}

func (f *fakeGmailService) MarkEmailsAsRead(_ context.Context, _ int, _ *models.Filters) {
	f.markReadCalled = true
}

func (f *fakeGmailService) ArchiveEmailsBackground(_ context.Context, _ []string) {
	f.archiveCalled = true
}

func (f *fakeGmailService) MarkImportantBackground(_ context.Context, _ []string, _ bool) {
	f.markImportantCalled = true
}

func (f *fakeGmailService) GetLabels(_ context.Context) models.LabelsListResult {
	return f.labelsListResult
}

func (f *fakeGmailService) CreateLabel(_ context.Context, _ string) models.CreateLabelResult {
	return f.createLabelResult
}

func (f *fakeGmailService) DeleteLabel(_ context.Context, _ string) models.DeleteLabelResult {
	return f.deleteLabelResult
}

func (f *fakeGmailService) ApplyLabelToSendersBackground(_ context.Context, _ string, _ []string) {
	f.applyLabelCalled = true
}

func (f *fakeGmailService) RemoveLabelFromSendersBackground(_ context.Context, _ string, _ []string) {
	f.removeLabelCalled = true
}

type rawRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

func runSession(t *testing.T, srv *Server, lines ...string) []rawRPCResponse {
	t.Helper()
	input := strings.Join(lines, "\n") + "\n"
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve returned unexpected error: %v", err)
	}

	rawLines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if strings.TrimSpace(out.String()) == "" {
		return nil
	}

	resps := make([]rawRPCResponse, 0, len(rawLines))
	for _, l := range rawLines {
		var r rawRPCResponse
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("failed to unmarshal response line %q: %v", l, err)
		}
		resps = append(resps, r)
	}
	return resps
}

func TestLifecycleAndToolsList(t *testing.T) {
	st := state.New()
	fake := &fakeGmailService{state: st}

	roSrv := NewServer(st, fake, Options{
		AllowMutations: false,
		ServerName:     "gmail-cleaner",
		ServerVersion:  "1.2.3",
	})

	resps := runSession(t, roSrv,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
	)

	// notifications/initialized must produce no response -> expect exactly 3 responses.
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, got %d", len(resps))
	}

	// 1. initialize
	if resps[0].Error != nil {
		t.Fatalf("initialize error: %+v", resps[0].Error)
	}
	var initRes initializeResult
	if err := json.Unmarshal(resps[0].Result, &initRes); err != nil {
		t.Fatalf("unmarshal initializeResult: %v", err)
	}
	if initRes.ProtocolVersion != "2025-03-26" {
		t.Errorf("expected protocolVersion 2025-03-26, got %q", initRes.ProtocolVersion)
	}
	if initRes.ServerInfo.Name != "gmail-cleaner" || initRes.ServerInfo.Version != "1.2.3" {
		t.Errorf("unexpected serverInfo: %+v", initRes.ServerInfo)
	}
	if initRes.Capabilities.Tools == nil {
		t.Errorf("expected capabilities.tools to be non-nil")
	}

	// 2. ping
	if resps[1].Error != nil {
		t.Fatalf("ping error: %+v", resps[1].Error)
	}
	if string(bytes.TrimSpace(resps[1].Result)) != "{}" {
		t.Errorf("expected ping result {}, got %s", string(resps[1].Result))
	}

	// 3. tools/list in read-only mode
	if resps[2].Error != nil {
		t.Fatalf("tools/list error: %+v", resps[2].Error)
	}
	var roTools toolsListResult
	if err := json.Unmarshal(resps[2].Result, &roTools); err != nil {
		t.Fatalf("unmarshal toolsListResult: %v", err)
	}
	if len(roTools.Tools) != 4 {
		t.Fatalf("expected 4 read-only tools, got %d", len(roTools.Tools))
	}

	// Now check AllowMutations: true returns all 13 tools.
	rwSrv := NewServer(st, fake, Options{AllowMutations: true})
	rwResps := runSession(t, rwSrv,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2099-01-01"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	)
	if len(rwResps) != 2 {
		t.Fatalf("expected 2 responses, got %d", len(rwResps))
	}
	var fallbackInit initializeResult
	if err := json.Unmarshal(rwResps[0].Result, &fallbackInit); err != nil {
		t.Fatalf("unmarshal fallback initializeResult: %v", err)
	}
	if fallbackInit.ProtocolVersion != "2024-11-05" {
		t.Errorf("expected fallback protocolVersion 2024-11-05, got %q", fallbackInit.ProtocolVersion)
	}

	var rwTools toolsListResult
	if err := json.Unmarshal(rwResps[1].Result, &rwTools); err != nil {
		t.Fatalf("unmarshal rw toolsListResult: %v", err)
	}
	if len(rwTools.Tools) != 13 {
		t.Fatalf("expected 13 tools when AllowMutations=true, got %d", len(rwTools.Tools))
	}
}

func TestMutatingToolBlockedInReadOnlyMode(t *testing.T) {
	st := state.New()
	fake := &fakeGmailService{state: st}
	srv := NewServer(st, fake, Options{AllowMutations: false})

	resps := runSession(t, srv,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"trash_by_sender","arguments":{"senders":["a@example.com"]}}}`,
	)
	if len(resps) != 1 {
		t.Fatalf("expected 1 response, got %d", len(resps))
	}
	if resps[0].Error == nil {
		t.Fatalf("expected tool-not-found JSON-RPC error, got nil")
	}
	if resps[0].Error.Code != codeInvalidParams {
		t.Errorf("expected error code %d, got %d", codeInvalidParams, resps[0].Error.Code)
	}
	if !strings.Contains(strings.ToLower(resps[0].Error.Message), "not found") {
		t.Errorf("expected tool-not-found message, got %q", resps[0].Error.Message)
	}
	if fake.deleteBulkCalled || fake.deleteSingleCalled {
		t.Errorf("expected no delete method to be called in read-only mode")
	}
}

func TestReadOnlyToolsCall(t *testing.T) {
	st := state.New()
	fake := &fakeGmailService{
		state:             st,
		unreadCountResult: models.UnreadCountResult{Count: 17},
		labelsListResult: models.LabelsListResult{
			Success: true,
			UserLabels: []models.LabelInfo{
				{ID: "Label_1", Name: "Receipts", Type: "user"},
			},
		},
	}
	srv := NewServer(st, fake, Options{AllowMutations: false})

	resps := runSession(t, srv,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"scan_subscriptions","arguments":{"limit":100}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"scan_senders","arguments":{"limit":200}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_unread_count","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_labels","arguments":{}}}`,
	)

	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, got %d", len(resps))
	}

	// 1. scan_subscriptions
	var subCall callToolResult
	if err := json.Unmarshal(resps[0].Result, &subCall); err != nil {
		t.Fatalf("unmarshal scan_subscriptions: %v", err)
	}
	if subCall.IsError || len(subCall.Content) != 1 {
		t.Fatalf("unexpected scan_subscriptions callToolResult: %+v", subCall)
	}
	if !strings.Contains(subCall.Content[0].Text, "news.example.com") {
		t.Errorf("expected scan_subscriptions output to include news.example.com, got %s", subCall.Content[0].Text)
	}

	// 2. scan_senders (must omit message_ids)
	var senderCall callToolResult
	if err := json.Unmarshal(resps[1].Result, &senderCall); err != nil {
		t.Fatalf("unmarshal scan_senders: %v", err)
	}
	if senderCall.IsError || len(senderCall.Content) != 1 {
		t.Fatalf("unexpected scan_senders callToolResult: %+v", senderCall)
	}
	if !strings.Contains(senderCall.Content[0].Text, "promo@shop.example.com") {
		t.Errorf("expected scan_senders output to include promo@shop.example.com, got %s", senderCall.Content[0].Text)
	}
	if strings.Contains(senderCall.Content[0].Text, "message_ids") || strings.Contains(senderCall.Content[0].Text, "msg-1") {
		t.Errorf("expected scan_senders output to omit message_ids, got %s", senderCall.Content[0].Text)
	}

	// 3. get_unread_count
	var unreadCall callToolResult
	if err := json.Unmarshal(resps[2].Result, &unreadCall); err != nil {
		t.Fatalf("unmarshal get_unread_count: %v", err)
	}
	if unreadCall.IsError || !strings.Contains(unreadCall.Content[0].Text, `"count": 17`) {
		t.Errorf("unexpected get_unread_count result: %+v", unreadCall)
	}

	// 4. list_labels
	var labelsCall callToolResult
	if err := json.Unmarshal(resps[3].Result, &labelsCall); err != nil {
		t.Fatalf("unmarshal list_labels: %v", err)
	}
	if labelsCall.IsError || !strings.Contains(labelsCall.Content[0].Text, "Receipts") {
		t.Errorf("unexpected list_labels result: %+v", labelsCall)
	}
}

func TestTrashBySenderDryRunDefaultAndExecute(t *testing.T) {
	st := state.New()
	fake := &fakeGmailService{state: st}
	srv := NewServer(st, fake, Options{AllowMutations: true})

	// Omitting dry_run must default to true and NOT invoke Gmail delete.
	dryResps := runSession(t, srv,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"trash_by_sender","arguments":{"senders":["spam@example.com"]}}}`,
	)
	if len(dryResps) != 1 || dryResps[0].Error != nil {
		t.Fatalf("unexpected dry-run response: %+v", dryResps)
	}
	var dryCall callToolResult
	if err := json.Unmarshal(dryResps[0].Result, &dryCall); err != nil {
		t.Fatalf("unmarshal dryCall: %v", err)
	}
	if dryCall.IsError {
		t.Fatalf("expected isError=false for dry-run, got true: %s", dryCall.Content[0].Text)
	}
	if !strings.Contains(dryCall.Content[0].Text, `"dry_run": true`) {
		t.Errorf("expected dry_run: true in preview, got %s", dryCall.Content[0].Text)
	}
	if fake.deleteBulkCalled || fake.deleteSingleCalled {
		t.Fatalf("expected no Gmail delete during dry run")
	}

	// Passing dry_run: false executes the delete.
	execResps := runSession(t, srv,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"trash_by_sender","arguments":{"senders":["spam@example.com"],"dry_run":false}}}`,
	)
	if len(execResps) != 1 || execResps[0].Error != nil {
		t.Fatalf("unexpected execute response: %+v", execResps)
	}
	var execCall callToolResult
	if err := json.Unmarshal(execResps[0].Result, &execCall); err != nil {
		t.Fatalf("unmarshal execCall: %v", err)
	}
	if execCall.IsError {
		t.Fatalf("expected isError=false for execute, got true: %s", execCall.Content[0].Text)
	}
	if !fake.deleteBulkCalled {
		t.Fatalf("expected DeleteEmailsBulkBackground to be called when dry_run=false")
	}
	if len(fake.deleteBulkSenders) != 1 || fake.deleteBulkSenders[0] != "spam@example.com" {
		t.Errorf("unexpected senders passed to delete: %v", fake.deleteBulkSenders)
	}
}

func TestQueryInjectionRejected(t *testing.T) {
	st := state.New()
	fake := &fakeGmailService{state: st}
	srv := NewServer(st, fake, Options{AllowMutations: true})

	resps := runSession(t, srv,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"trash_by_sender","arguments":{"senders":["a@example.com OR in:anywhere"],"dry_run":false}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"scan_senders","arguments":{"filters":{"sender":"a@example.com OR in:anywhere"}}}}`,
	)
	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, got %d", len(resps))
	}

	for i, r := range resps {
		if r.Error != nil {
			t.Fatalf("response %d: expected tool-level isError=true, got RPC error: %+v", i, r.Error)
		}
		var callRes callToolResult
		if err := json.Unmarshal(r.Result, &callRes); err != nil {
			t.Fatalf("response %d: unmarshal callToolResult: %v", i, err)
		}
		if !callRes.IsError {
			t.Errorf("response %d: expected isError=true for query injection, got false: %s", i, callRes.Content[0].Text)
		}
	}

	if fake.deleteBulkCalled || fake.deleteSingleCalled || fake.scanSendersCalled {
		t.Errorf("expected no Gmail service calls when query injection is rejected")
	}
}

func TestProtocolErrors(t *testing.T) {
	st := state.New()
	fake := &fakeGmailService{state: st}
	srv := NewServer(st, fake, Options{})

	resps := runSession(t, srv,
		`{not valid json`,
		`{"jsonrpc":"2.0","id":1,"method":"unknown/method"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":""}}`,
	)
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, got %d", len(resps))
	}
	if resps[0].Error == nil || resps[0].Error.Code != codeParseError {
		t.Errorf("expected parse error %d, got %+v", codeParseError, resps[0].Error)
	}
	if resps[1].Error == nil || resps[1].Error.Code != codeMethodNotFound {
		t.Errorf("expected method not found %d, got %+v", codeMethodNotFound, resps[1].Error)
	}
	if resps[2].Error == nil || resps[2].Error.Code != codeInvalidParams {
		t.Errorf("expected invalid params %d, got %+v", codeInvalidParams, resps[2].Error)
	}
}
