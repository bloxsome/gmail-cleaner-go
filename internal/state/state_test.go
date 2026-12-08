package state

import (
	"fmt"
	"reflect"
	"sync"
	"testing"

	gmailv1 "google.golang.org/api/gmail/v1"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
)

func TestAppState_DefaultsAndResets(t *testing.T) {
	st := New()

	if st.GetScanStatus().Message != "Ready" || st.GetScanStatus().Done {
		t.Fatalf("unexpected default scan status: %+v", st.GetScanStatus())
	}
	if st.GetMarkReadStatus().Message != "Ready" || st.GetMarkReadStatus().MarkedCount != 0 {
		t.Fatalf("unexpected default mark read status: %+v", st.GetMarkReadStatus())
	}
	if st.GetDeleteScanStatus().Message != "Ready" {
		t.Fatalf("unexpected default delete scan status: %+v", st.GetDeleteScanStatus())
	}
	if st.GetDeleteBulkStatus().Message != "Ready" {
		t.Fatalf("unexpected default delete bulk status: %+v", st.GetDeleteBulkStatus())
	}
	if st.GetDownloadStatus().Message != "Ready" {
		t.Fatalf("unexpected default download status: %+v", st.GetDownloadStatus())
	}
	if st.GetLabelOperationStatus().Message != "Ready" {
		t.Fatalf("unexpected default label op status: %+v", st.GetLabelOperationStatus())
	}
	if st.GetArchiveStatus().Message != "Ready" {
		t.Fatalf("unexpected default archive status: %+v", st.GetArchiveStatus())
	}
	if st.GetImportantStatus().Message != "Ready" {
		t.Fatalf("unexpected default important status: %+v", st.GetImportantStatus())
	}

	// Mutate and reset.
	st.SetScanResults([]models.ScanResult{{Domain: "a.com", Count: 5}})
	st.UpdateScanStatus(func(s *models.ScanStatus) {
		s.Progress = 100
		s.Done = true
		s.Message = "Done"
	})
	st.ResetScan()
	if len(st.GetScanResults()) != 0 || st.GetScanStatus().Progress != 0 || st.GetScanStatus().Done {
		t.Fatalf("ResetScan did not restore defaults")
	}

	// Download CSV should be stripped from GetDownloadStatus but returned by GetDownloadCSV.
	csv := "a,b\n1,2\n"
	st.UpdateDownloadStatus(func(s *models.DownloadStatus) {
		s.CSVData = &csv
		s.Done = true
	})
	if st.GetDownloadStatus().CSVData != nil {
		t.Fatalf("expected GetDownloadStatus to hide CSVData")
	}
	if got := st.GetDownloadCSV(); got == nil || *got != csv {
		t.Fatalf("expected GetDownloadCSV to return csv, got %v", got)
	}
	st.ResetDownload()
	if st.GetDownloadCSV() != nil {
		t.Fatalf("expected ResetDownload to clear CSVData")
	}

	// RemoveDeleteScanSenders filters matching emails.
	st.SetDeleteScanResults([]models.DeleteScanResult{
		{Email: "a@example.com", Count: 2},
		{Email: "b@example.com", Count: 3},
		{Email: "c@example.com", Count: 1},
	})
	st.RemoveDeleteScanSenders([]string{"a@example.com", "c@example.com"})
	remaining := st.GetDeleteScanResults()
	if len(remaining) != 1 || remaining[0].Email != "b@example.com" {
		t.Fatalf("unexpected remaining delete scan results: %+v", remaining)
	}
}

func TestAppState_OAuthAndPendingURLCopies(t *testing.T) {
	st := New()
	urlVal := "https://example.com/auth"
	st.SetPendingAuthURL(&urlVal)
	urlVal = "mutated"

	gotURL := st.GetPendingAuthURL()
	if gotURL == nil || *gotURL != "https://example.com/auth" {
		t.Fatalf("expected defensive copy of pendingAuthURL, got %v", gotURL)
	}

	stateVal := "csrf-123"
	st.SetOAuthState(&stateVal)
	stateVal = "mutated"

	gotState := st.GetOAuthState()
	if gotState == nil || *gotState != "csrf-123" {
		t.Fatalf("expected defensive copy of oauthState, got %v", gotState)
	}

	st.SetPendingAuthURL(nil)
	st.SetOAuthState(nil)
	if st.GetPendingAuthURL() != nil || st.GetOAuthState() != nil {
		t.Fatalf("expected nil after clearing")
	}
}

func TestAppState_ConcurrentAccess(t *testing.T) {
	st := New()
	var wg sync.WaitGroup

	for i := 0; i < 20; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			email := fmt.Sprintf("user%d@example.com", i)
			st.SetCurrentUser(&email, true)
			_ = st.GetCurrentUser()

			csrf := fmt.Sprintf("state-%d", i)
			st.SetOAuthState(&csrf)
			_ = st.GetOAuthState()

			st.UpdateScanStatus(func(s *models.ScanStatus) {
				s.Progress = i
				s.Message = fmt.Sprintf("Step %d", i)
			})
			_ = st.GetScanStatus()

			st.SetScanResults([]models.ScanResult{{Domain: fmt.Sprintf("d%d.com", i), Count: i}})
			_ = st.GetScanResults()

			st.UpdateArchiveStatus(func(s *models.ArchiveStatus) {
				s.ArchivedCount = i
			})
			_ = st.GetArchiveStatus()

			st.UpdateImportantStatus(func(s *models.ImportantStatus) {
				s.AffectedCount = i
			})
			_ = st.GetImportantStatus()

			st.UpdateLabelOperationStatus(func(s *models.LabelOperationStatus) {
				s.AffectedCount = i
			})
			_ = st.GetLabelOperationStatus()

			st.UpdateDeleteBulkStatus(func(s *models.DeleteBulkStatus) {
				s.DeletedCount = i
			})
			_ = st.GetDeleteBulkStatus()
		}()
	}

	wg.Wait()
}

func TestAppState_MessageMetadataCache(t *testing.T) {
	st := New()

	// Empty cache returns all IDs as missing.
	cached, missing := st.GetCachedMessages([]string{"m1", "m2"})
	if len(cached) != 0 || !reflect.DeepEqual(missing, []string{"m1", "m2"}) {
		t.Fatalf("expected empty cache and missing [m1 m2], got cached=%v missing=%v", cached, missing)
	}

	// Nil/empty entries are ignored safely.
	st.PutCachedMessages(nil)
	st.PutCachedMessages([]*gmailv1.Message{nil, {Id: ""}})
	cached, missing = st.GetCachedMessages([]string{"m1"})
	if len(cached) != 0 || !reflect.DeepEqual(missing, []string{"m1"}) {
		t.Fatalf("expected nil/empty messages ignored, got cached=%v missing=%v", cached, missing)
	}

	// Store valid messages and query partial hit.
	m1 := &gmailv1.Message{Id: "m1", SizeEstimate: 100, LabelIds: []string{"INBOX"}}
	m2 := &gmailv1.Message{Id: "m2", SizeEstimate: 250, LabelIds: []string{"UNREAD"}}
	st.PutCachedMessages([]*gmailv1.Message{m1, m2})

	cached, missing = st.GetCachedMessages([]string{"m1", "m2", "m3"})
	if len(cached) != 2 || cached["m1"] != m1 || cached["m2"] != m2 {
		t.Fatalf("expected m1 and m2 in cache, got %+v", cached)
	}
	if !reflect.DeepEqual(missing, []string{"m3"}) {
		t.Fatalf("expected missing=[m3], got %v", missing)
	}

	// Updating an existing ID replaces its cached entry.
	m1Updated := &gmailv1.Message{Id: "m1", SizeEstimate: 999}
	st.PutCachedMessages([]*gmailv1.Message{m1Updated})
	cached, _ = st.GetCachedMessages([]string{"m1"})
	if cached["m1"] == nil || cached["m1"].SizeEstimate != 999 {
		t.Fatalf("expected updated m1 in cache, got %+v", cached["m1"])
	}
}

func TestAppState_PendingAuthOwner(t *testing.T) {
	st := New()
	if got := st.GetPendingAuthOwner(); got != "" {
		t.Fatalf("expected empty default pendingAuthOwner, got %q", got)
	}

	url := "https://accounts.google.com/o/oauth2/auth"
	st.SetPendingAuthURL(&url)
	st.SetPendingAuthOwner("session-123")
	if got := st.GetPendingAuthOwner(); got != "session-123" {
		t.Fatalf("expected session-123, got %q", got)
	}

	// Clearing pendingAuthURL also clears pendingAuthOwner.
	st.SetPendingAuthURL(nil)
	if got := st.GetPendingAuthOwner(); got != "" {
		t.Fatalf("expected pendingAuthOwner cleared when pendingAuthURL set to nil, got %q", got)
	}
}

func TestAppState_ResetAll(t *testing.T) {
	st := New()

	email := "user@example.com"
	authURL := "https://accounts.google.com/o/oauth2/auth"
	oauthSt := "csrf-token"
	csvData := "id,from\n1,a@b.com\n"
	errMsg := "some error"

	st.SetCurrentUser(&email, true)
	st.SetPendingAuthURL(&authURL)
	st.SetPendingAuthOwner("owner-1")
	st.SetOAuthState(&oauthSt)
	st.SetScanResults([]models.ScanResult{{Domain: "example.com", Count: 3}})
	st.UpdateScanStatus(func(s *models.ScanStatus) {
		s.Progress = 80
		s.Message = "Scanning"
		s.Done = true
		s.Error = &errMsg
	})
	st.UpdateMarkReadStatus(func(s *models.MarkReadStatus) {
		s.Progress = 100
		s.Message = "Done"
		s.Done = true
		s.MarkedCount = 42
		s.Error = &errMsg
	})
	st.SetDeleteScanResults([]models.DeleteScanResult{{Email: "a@b.com", Count: 2}})
	st.UpdateDeleteScanStatus(func(s *models.ScanStatus) {
		s.Progress = 50
		s.Message = "Scanning"
		s.Done = true
		s.Error = &errMsg
	})
	st.UpdateDeleteBulkStatus(func(s *models.DeleteBulkStatus) {
		s.Progress = 75
		s.Message = "Deleting"
		s.Done = true
		s.DeletedCount = 10
		s.Error = &errMsg
	})
	st.UpdateDownloadStatus(func(s *models.DownloadStatus) {
		s.Progress = 100
		s.Message = "Ready to download"
		s.Done = true
		s.CSVData = &csvData
		s.Error = &errMsg
	})
	st.UpdateLabelOperationStatus(func(s *models.LabelOperationStatus) {
		s.Progress = 60
		s.Message = "Labeling"
		s.Done = true
		s.AffectedCount = 5
		s.Error = &errMsg
	})
	st.UpdateArchiveStatus(func(s *models.ArchiveStatus) {
		s.Progress = 90
		s.Message = "Archiving"
		s.Done = true
		s.ArchivedCount = 8
		s.Error = &errMsg
	})
	st.UpdateImportantStatus(func(s *models.ImportantStatus) {
		s.Progress = 100
		s.Message = "Marking"
		s.Done = true
		s.AffectedCount = 4
		s.Error = &errMsg
	})
	st.PutCachedMessages([]*gmailv1.Message{{Id: "m1"}, {Id: "m2"}})

	st.ResetAll()

	if u := st.GetCurrentUser(); u.LoggedIn || u.Email != nil {
		t.Errorf("expected logged-out user after ResetAll, got %+v", u)
	}
	if st.GetPendingAuthURL() != nil || st.GetPendingAuthOwner() != "" || st.GetOAuthState() != nil {
		t.Errorf("expected OAuth state cleared after ResetAll")
	}
	if len(st.GetScanResults()) != 0 {
		t.Errorf("expected empty scanResults after ResetAll")
	}
	if s := st.GetScanStatus(); s.Progress != 0 || s.Message != "Ready" || s.Done || s.Error != nil {
		t.Errorf("unexpected scanStatus after ResetAll: %+v", s)
	}
	if s := st.GetMarkReadStatus(); s.Progress != 0 || s.Message != "Ready" || s.Done || s.Error != nil || s.MarkedCount != 0 {
		t.Errorf("unexpected markReadStatus after ResetAll: %+v", s)
	}
	if len(st.GetDeleteScanResults()) != 0 {
		t.Errorf("expected empty deleteScanResults after ResetAll")
	}
	if s := st.GetDeleteScanStatus(); s.Progress != 0 || s.Message != "Ready" || s.Done || s.Error != nil {
		t.Errorf("unexpected deleteScanStatus after ResetAll: %+v", s)
	}
	if s := st.GetDeleteBulkStatus(); s.Progress != 0 || s.Message != "Ready" || s.Done || s.Error != nil || s.DeletedCount != 0 {
		t.Errorf("unexpected deleteBulkStatus after ResetAll: %+v", s)
	}
	if s := st.GetDownloadStatus(); s.Progress != 0 || s.Message != "Ready" || s.Done || s.Error != nil {
		t.Errorf("unexpected downloadStatus after ResetAll: %+v", s)
	}
	if st.GetDownloadCSV() != nil {
		t.Errorf("expected nil download CSV after ResetAll")
	}
	if s := st.GetLabelOperationStatus(); s.Progress != 0 || s.Message != "Ready" || s.Done || s.Error != nil || s.AffectedCount != 0 {
		t.Errorf("unexpected labelOperationStatus after ResetAll: %+v", s)
	}
	if s := st.GetArchiveStatus(); s.Progress != 0 || s.Message != "Ready" || s.Done || s.Error != nil || s.ArchivedCount != 0 {
		t.Errorf("unexpected archiveStatus after ResetAll: %+v", s)
	}
	if s := st.GetImportantStatus(); s.Progress != 0 || s.Message != "Ready" || s.Done || s.Error != nil || s.AffectedCount != 0 {
		t.Errorf("unexpected importantStatus after ResetAll: %+v", s)
	}
	cached, missing := st.GetCachedMessages([]string{"m1", "m2"})
	if len(cached) != 0 || !reflect.DeepEqual(missing, []string{"m1", "m2"}) {
		t.Errorf("expected metadata cache wiped after ResetAll, got cached=%v missing=%v", cached, missing)
	}
}
