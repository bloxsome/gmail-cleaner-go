package state

import (
	"sync"

	gmailv1 "google.golang.org/api/gmail/v1"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
)

const maxCachedMessages = 25000

// AppState holds thread-safe runtime state for background operations, results,
// and OAuth flow coordination.
type AppState struct {
	mu sync.RWMutex

	currentUser          models.AuthStatus
	scanResults          []models.ScanResult
	scanStatus           models.ScanStatus
	markReadStatus       models.MarkReadStatus
	deleteScanResults    []models.DeleteScanResult
	deleteScanStatus     models.ScanStatus
	deleteBulkStatus     models.DeleteBulkStatus
	downloadStatus       models.DownloadStatus
	pendingAuthURL       *string
	pendingAuthOwner     string
	oauthState           *string
	labelOperationStatus models.LabelOperationStatus
	archiveStatus        models.ArchiveStatus
	importantStatus      models.ImportantStatus
	msgMetaCache         map[string]*gmailv1.Message
}

// New returns an initialized AppState with default "Ready" statuses.
func New() *AppState {
	s := &AppState{}
	s.ResetAll()
	return s
}

// ResetAll clears all user, OAuth, scan, download, and operation state.
func (s *AppState) ResetAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.currentUser = models.AuthStatus{Email: nil, LoggedIn: false}
	s.pendingAuthURL = nil
	s.pendingAuthOwner = ""
	s.oauthState = nil
	s.scanResults = []models.ScanResult{}
	s.scanStatus = models.ScanStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
	s.markReadStatus = models.MarkReadStatus{Progress: 0, Message: "Ready", Done: false, Error: nil, MarkedCount: 0}
	s.deleteScanResults = []models.DeleteScanResult{}
	s.deleteScanStatus = models.ScanStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
	s.deleteBulkStatus = models.DeleteBulkStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
	s.downloadStatus = models.DownloadStatus{Progress: 0, Message: "Ready", Done: false, Error: nil, CSVData: nil}
	s.labelOperationStatus = models.LabelOperationStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
	s.archiveStatus = models.ArchiveStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
	s.importantStatus = models.ImportantStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
	s.msgMetaCache = make(map[string]*gmailv1.Message)
}

// GetCachedMessages returns cached message metadata for ids and the subset of IDs not yet cached.
func (s *AppState) GetCachedMessages(ids []string) (map[string]*gmailv1.Message, []string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cached := make(map[string]*gmailv1.Message, len(ids))
	missing := make([]string, 0)
	for _, id := range ids {
		if msg, ok := s.msgMetaCache[id]; ok && msg != nil {
			cached[id] = msg
		} else {
			missing = append(missing, id)
		}
	}
	return cached, missing
}

// PutCachedMessages stores fetched message metadata in the session cache (bounded to maxCachedMessages).
func (s *AppState) PutCachedMessages(msgs []*gmailv1.Message) {
	if len(msgs) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.msgMetaCache == nil {
		s.msgMetaCache = make(map[string]*gmailv1.Message)
	}
	for _, msg := range msgs {
		if msg == nil || msg.Id == "" {
			continue
		}
		if len(s.msgMetaCache) >= maxCachedMessages {
			if _, exists := s.msgMetaCache[msg.Id]; !exists {
				continue
			}
		}
		s.msgMetaCache[msg.Id] = msg
	}
}

// --- Current User ---

func (s *AppState) GetCurrentUser() models.AuthStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.currentUser
}

func (s *AppState) SetCurrentUser(email *string, loggedIn bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.currentUser = models.AuthStatus{Email: email, LoggedIn: loggedIn}
}

// --- OAuth State & Pending URL ---

func (s *AppState) GetPendingAuthURL() *string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.pendingAuthURL == nil {
		return nil
	}
	v := *s.pendingAuthURL
	return &v
}

func (s *AppState) SetPendingAuthURL(u *string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u == nil {
		s.pendingAuthURL = nil
		s.pendingAuthOwner = ""
		return
	}
	v := *u
	s.pendingAuthURL = &v
}

func (s *AppState) SetPendingAuthOwner(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pendingAuthOwner = sessionID
}

func (s *AppState) GetPendingAuthOwner() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.pendingAuthOwner
}

func (s *AppState) GetOAuthState() *string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.oauthState == nil {
		return nil
	}
	v := *s.oauthState
	return &v
}

func (s *AppState) SetOAuthState(st *string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st == nil {
		s.oauthState = nil
		return
	}
	v := *st
	s.oauthState = &v
}

// --- Scan ---

func (s *AppState) ResetScan() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scanResults = []models.ScanResult{}
	s.scanStatus = models.ScanStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
}

func (s *AppState) GetScanStatus() models.ScanStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.scanStatus
}

func (s *AppState) UpdateScanStatus(fn func(*models.ScanStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.scanStatus)
}

func (s *AppState) GetScanResults() []models.ScanResult {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]models.ScanResult, len(s.scanResults))
	copy(out, s.scanResults)
	return out
}

func (s *AppState) SetScanResults(results []models.ScanResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if results == nil {
		s.scanResults = []models.ScanResult{}
		return
	}
	s.scanResults = results
}

// --- Mark Read ---

func (s *AppState) ResetMarkRead() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.markReadStatus = models.MarkReadStatus{Progress: 0, Message: "Ready", Done: false, Error: nil, MarkedCount: 0}
}

func (s *AppState) GetMarkReadStatus() models.MarkReadStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.markReadStatus
}

func (s *AppState) UpdateMarkReadStatus(fn func(*models.MarkReadStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.markReadStatus)
}

// --- Delete Scan ---

func (s *AppState) ResetDeleteScan() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteScanResults = []models.DeleteScanResult{}
	s.deleteScanStatus = models.ScanStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
}

func (s *AppState) GetDeleteScanStatus() models.ScanStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.deleteScanStatus
}

func (s *AppState) UpdateDeleteScanStatus(fn func(*models.ScanStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.deleteScanStatus)
}

func (s *AppState) GetDeleteScanResults() []models.DeleteScanResult {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]models.DeleteScanResult, len(s.deleteScanResults))
	copy(out, s.deleteScanResults)
	return out
}

func (s *AppState) SetDeleteScanResults(results []models.DeleteScanResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if results == nil {
		s.deleteScanResults = []models.DeleteScanResult{}
		return
	}
	s.deleteScanResults = results
}

func (s *AppState) RemoveDeleteScanSenders(senders []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	remove := make(map[string]struct{}, len(senders))
	for _, sender := range senders {
		remove[sender] = struct{}{}
	}
	filtered := make([]models.DeleteScanResult, 0, len(s.deleteScanResults))
	for _, r := range s.deleteScanResults {
		if _, drop := remove[r.Email]; !drop {
			filtered = append(filtered, r)
		}
	}
	s.deleteScanResults = filtered
}

// --- Delete Bulk ---

func (s *AppState) ResetDeleteBulk() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteBulkStatus = models.DeleteBulkStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
}

func (s *AppState) GetDeleteBulkStatus() models.DeleteBulkStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.deleteBulkStatus
}

func (s *AppState) UpdateDeleteBulkStatus(fn func(*models.DeleteBulkStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.deleteBulkStatus)
}

// --- Download ---

func (s *AppState) ResetDownload() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.downloadStatus = models.DownloadStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
}

func (s *AppState) GetDownloadStatus() models.DownloadStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st := s.downloadStatus
	st.CSVData = nil
	return st
}

func (s *AppState) GetDownloadCSV() *string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.downloadStatus.CSVData == nil {
		return nil
	}
	v := *s.downloadStatus.CSVData
	return &v
}

func (s *AppState) UpdateDownloadStatus(fn func(*models.DownloadStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.downloadStatus)
}

// --- Label Operation ---

func (s *AppState) ResetLabelOperation() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.labelOperationStatus = models.LabelOperationStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
}

func (s *AppState) GetLabelOperationStatus() models.LabelOperationStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.labelOperationStatus
}

func (s *AppState) UpdateLabelOperationStatus(fn func(*models.LabelOperationStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.labelOperationStatus)
}

// --- Archive ---

func (s *AppState) ResetArchive() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.archiveStatus = models.ArchiveStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
}

func (s *AppState) GetArchiveStatus() models.ArchiveStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.archiveStatus
}

func (s *AppState) UpdateArchiveStatus(fn func(*models.ArchiveStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.archiveStatus)
}

// --- Important ---

func (s *AppState) ResetImportant() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.importantStatus = models.ImportantStatus{Progress: 0, Message: "Ready", Done: false, Error: nil}
}

func (s *AppState) GetImportantStatus() models.ImportantStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.importantStatus
}

func (s *AppState) UpdateImportantStatus(fn func(*models.ImportantStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.importantStatus)
}
