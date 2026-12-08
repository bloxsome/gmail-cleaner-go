package state

import (
	"fmt"
	"sync"
	"testing"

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
