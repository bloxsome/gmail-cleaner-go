/**
 * Gmail Unsubscribe - Main Entry Point
 * Initializes the application and loads all modules
 */

// Global state
window.GmailCleaner = {
    results: [],
    deleteResults: [],
    scanning: false,
    deleteScanning: false,
    currentView: 'login'
};

// Automatically attach the session-bound CSRF token to mutating same-origin API requests.
(function () {
    const originalFetch = window.fetch.bind(window);
    window.fetch = function (input, init) {
        const url = typeof input === 'string' ? input : (input && input.url) || '';
        const method = ((init && init.method) || (typeof input !== 'string' && input && input.method) || 'GET').toUpperCase();
        if (url.startsWith('/api/') && method !== 'GET' && method !== 'HEAD') {
            const meta = document.querySelector('meta[name="csrf-token"]');
            const token = meta ? meta.getAttribute('content') : '';
            if (token) {
                init = Object.assign({}, init);
                const headers = new Headers(init.headers || (typeof input !== 'string' && input && input.headers) || undefined);
                if (!headers.has('X-CSRF-Token')) {
                    headers.set('X-CSRF-Token', token);
                }
                init.headers = headers;
            }
        }
        return originalFetch(input, init);
    };
})();

// Initialize on page load
document.addEventListener('DOMContentLoaded', () => {
    GmailCleaner.UI.initTheme();
    GmailCleaner.Auth.checkStatus();
    GmailCleaner.Auth.checkWebAuthMode();
    GmailCleaner.UI.setupNavigation();
    GmailCleaner.Filters.setup();
});
