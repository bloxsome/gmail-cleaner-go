/**
 * Gmail Unsubscribe - Filters Module
 */

window.GmailCleaner = window.GmailCleaner || {};

GmailCleaner.Filters = {
    litepicker: null,

    setup() {
        const clearBtn = document.getElementById('filterClearBtn');
        if (clearBtn) {
            clearBtn.addEventListener('click', () => this.clear());
        }

        // Setup date range picker
        this.setupDateRangePicker();

        // Listen for "Older than" dropdown changes
        const olderThanSelect = document.getElementById('filterOlderThan');
        if (olderThanSelect) {
            olderThanSelect.addEventListener('change', (e) => this.handleOlderThanChange(e));
        }

        // Live client-side filtering on filter control changes
        const largerThanSelect = document.getElementById('filterLargerThan');
        if (largerThanSelect) {
            largerThanSelect.addEventListener('change', () => this.onFilterChange());
        }

        const categorySelect = document.getElementById('filterCategory');
        if (categorySelect) {
            categorySelect.addEventListener('change', () => this.onFilterChange());
        }

        const senderInput = document.getElementById('filterSender');
        if (senderInput) {
            senderInput.addEventListener('input', () => this.onFilterChange());
        }

        const labelSelect = document.getElementById('filterLabel');
        if (labelSelect) {
            labelSelect.addEventListener('change', () => this.onFilterChange());
        }

        const dateRangeInput = document.getElementById('dateRangePicker');
        if (dateRangeInput) {
            dateRangeInput.addEventListener('input', () => this.onFilterChange());
            dateRangeInput.addEventListener('change', () => this.onFilterChange());
        }
    },

    setupDateRangePicker() {
        const dateRangeInput = document.getElementById('dateRangePicker');
        if (!dateRangeInput || !window.Litepicker) return;

        try {
            // Calculate default dates: today and 7 days ago
            const today = new Date();
            const sevenDaysAgo = new Date(today);
            sevenDaysAgo.setDate(sevenDaysAgo.getDate() - 7);

            // Initialize Litepicker with 7-day default window using Date objects
            this.litepicker = new Litepicker({
                element: dateRangeInput,
                singleMode: false,
                format: 'YYYY-MM-DD',
                returnFormat: 'YYYY-MM-DD',
                startDate: sevenDaysAgo,
                endDate: today,
                showTooltip: true,
                tooltipText: ['Start date', 'End date'],
                minDate: new Date(1970, 0, 1),
                maxDate: today,
                autoApply: true,
                inlineMode: false,
                position: 'bottom',
                allowEmptyRange: true,
                disallowEmptyRange: false,
                lang: 'en',
                setup: (picker) => {
                    picker.on('selected', () => this.onFilterChange());
                }
            });

            // Allow manual typing in the date input field
            dateRangeInput.removeAttribute('readonly');
            dateRangeInput.placeholder = 'YYYY-MM-DD - YYYY-MM-DD';

            dateRangeInput.addEventListener('click', () => {
                // Ensure widget shows when clicking the input
                if (this.litepicker) {
                    this.litepicker.show();
                }
            });

            dateRangeInput.addEventListener('keydown', (e) => {
                // Allow typing and common keys
                if (!['Tab', 'Backspace', 'Delete', 'ArrowLeft', 'ArrowRight', 'Enter'].includes(e.key) &&
                    !e.key.match(/[0-9\-\s]/)) {
                    e.preventDefault();
                }
            });
        } catch (error) {
            console.error('Error initializing Litepicker:', error);
        }
    },

    handleOlderThanChange(event) {
        const value = event.target.value;
        const dateRangeGroup = document.getElementById('dateRangeGroup');

        if (value === 'custom') {
            // Show custom date range picker
            dateRangeGroup?.classList.remove('hidden');
            // Reinitialize the picker to ensure it's fresh when shown
            if (!this.litepicker || !this.litepicker.getStartDate()) {
                this.setupDateRangePicker();
            }
        } else {
            // Hide custom date range picker - but DON'T clear the dates
            // so they persist if user switches back
            dateRangeGroup?.classList.add('hidden');
        }

        this.onFilterChange();
    },

    get() {
        const olderThanSelect = document.getElementById('filterOlderThan');
        const olderThanValue = olderThanSelect?.value || '';
        let olderThan = '';
        let afterDate = '';
        let beforeDate = '';

        // If custom date range is selected, use after/before date format
        if (olderThanValue === 'custom') {
            const dateRangeInput = document.getElementById('dateRangePicker');
            if (dateRangeInput && dateRangeInput.value) {
                // Parse the date range from the input (format: YYYY-MM-DD - YYYY-MM-DD)
                const dateRangeText = dateRangeInput.value;
                const dates = dateRangeText.split(' - ');

                if (dates.length === 2) {
                    const startDateStr = dates[0].trim();
                    const endDateStr = dates[1].trim();

                    // Validate date formats
                    if (/^\d{4}-\d{2}-\d{2}$/.test(startDateStr) && /^\d{4}-\d{2}-\d{2}$/.test(endDateStr)) {
                        // Convert YYYY-MM-DD to YYYY/MM/DD format for Gmail API
                        afterDate = startDateStr.replace(/-/g, '/');
                        // Add 1 day to end date for exclusive upper bound (before date)
                        const endDate = new Date(endDateStr + 'T00:00:00');
                        endDate.setDate(endDate.getDate() + 1);
                        beforeDate = endDate.toISOString().split('T')[0].replace(/-/g, '/');

                        console.log('Date range filter:', { startDateStr, endDateStr, afterDate, beforeDate });
                    }
                }
            }
        } else {
            olderThan = olderThanValue !== 'custom' ? olderThanValue : '';
        }

        const largerThan = document.getElementById('filterLargerThan')?.value || '';
        const category = document.getElementById('filterCategory')?.value || '';
        const sender = document.getElementById('filterSender')?.value?.trim() || '';
        const label = document.getElementById('filterLabel')?.value || '';

        return {
            older_than: olderThan,
            after_date: afterDate,
            before_date: beforeDate,
            larger_than: largerThan,
            category: category,
            sender: sender,
            label: label
        };
    },

    clear() {
        const olderThan = document.getElementById('filterOlderThan');
        const largerThan = document.getElementById('filterLargerThan');
        const category = document.getElementById('filterCategory');
        const sender = document.getElementById('filterSender');
        const label = document.getElementById('filterLabel');
        const dateRangeGroup = document.getElementById('dateRangeGroup');

        if (olderThan) olderThan.value = '';
        if (largerThan) largerThan.value = '';
        if (category) category.value = '';
        if (sender) sender.value = '';
        if (label) label.value = '';

        // Clear date picker
        if (this.litepicker) {
            this.litepicker.setDateRange(null, null);
        }
        const dateRangeInput = document.getElementById('dateRangePicker');
        if (dateRangeInput) {
            dateRangeInput.value = '';
        }

        // Hide date range group
        if (dateRangeGroup) {
            dateRangeGroup.classList.add('hidden');
        }

        this.onFilterChange();
    },

    hasActiveFilters(filters) {
        const f = filters || this.get();
        if (!f) return false;
        return Boolean(
            f.older_than ||
            f.after_date ||
            f.before_date ||
            f.larger_than ||
            f.category ||
            f.sender ||
            f.label
        );
    },

    parseSizeBytes(str) {
        if (!str) return 0;
        const match = String(str).trim().match(/^(\d+(?:\.\d+)?)\s*([KMG]?)(?:B)?$/i);
        if (!match) return 0;
        const value = parseFloat(match[1]);
        const unit = match[2].toUpperCase();
        const multipliers = {
            '': 1,
            'K': 1024,
            'M': 1024 * 1024,
            'G': 1024 * 1024 * 1024
        };
        return value * (multipliers[unit] || 1);
    },

    resolveLabelId(labelName) {
        if (!labelName) return null;
        const labelsObj = GmailCleaner.Labels && GmailCleaner.Labels.labels;
        if (!labelsObj) return null;
        const all = [...(labelsObj.user || []), ...(labelsObj.system || [])];
        const found = all.find(l => l.name === labelName || l.id === labelName);
        return found ? found.id : null;
    },

    matchesResult(result, filters) {
        if (!result) return false;
        if (!filters || !this.hasActiveFilters(filters)) return true;

        // 1. Sender filter (case-insensitive substring match)
        if (filters.sender) {
            const q = filters.sender.toLowerCase();
            const email = (result.email || '').toLowerCase();
            const domain = (result.domain || '').toLowerCase();
            const sender = (result.sender || '').toLowerCase();
            if (!email.includes(q) && !domain.includes(q) && !sender.includes(q)) {
                return false;
            }
        }

        // Parse cached result dates (first_date / last_date may be in either order)
        const parseTimestamp = (d) => {
            if (!d) return null;
            const ts = new Date(d).getTime();
            return isNaN(ts) ? null : ts;
        };
        const t1 = parseTimestamp(result.first_date);
        const t2 = parseTimestamp(result.last_date);
        const minTs = t1 !== null && t2 !== null ? Math.min(t1, t2) : (t1 !== null ? t1 : t2);
        const maxTs = t1 !== null && t2 !== null ? Math.max(t1, t2) : (t1 !== null ? t1 : t2);

        // 2. Older than filter (e.g. 7d, 30d, 90d, 180d, 365d)
        if (filters.older_than) {
            const match = String(filters.older_than).trim().match(/^(\d+)([dmy])$/i);
            if (match) {
                const num = parseInt(match[1], 10);
                const unit = match[2].toLowerCase();
                const days = unit === 'y' ? num * 365 : unit === 'm' ? num * 30 : num;
                const cutoff = Date.now() - days * 86400000;
                if (minTs === null || minTs >= cutoff) {
                    return false;
                }
            }
        }

        // 3. Custom date range filter (YYYY/MM/DD), checks overlap with [after, before)
        if (filters.after_date || filters.before_date) {
            if (minTs === null || maxTs === null) {
                return false;
            }
            const parseYmd = (str) => {
                if (!str) return null;
                const parts = str.split(/[\/-]/).map(Number);
                if (parts.length !== 3 || parts.some(isNaN)) return null;
                return new Date(parts[0], parts[1] - 1, parts[2]).getTime();
            };
            const afterTs = parseYmd(filters.after_date);
            const beforeTs = parseYmd(filters.before_date);
            if (afterTs !== null && maxTs < afterTs) {
                return false;
            }
            if (beforeTs !== null && minTs >= beforeTs) {
                return false;
            }
        }

        // 4. Larger than filter
        if (filters.larger_than) {
            const minBytes = this.parseSizeBytes(filters.larger_than);
            if (minBytes > 0 && (result.total_size || 0) < minBytes) {
                return false;
            }
        }

        const labelIds = Array.isArray(result.label_ids) ? result.label_ids : [];

        // 5. Category filter
        if (filters.category) {
            const categoryMap = {
                promotions: 'CATEGORY_PROMOTIONS',
                social: 'CATEGORY_SOCIAL',
                updates: 'CATEGORY_UPDATES',
                forums: 'CATEGORY_FORUMS',
                primary: 'CATEGORY_PERSONAL'
            };
            const catId = categoryMap[filters.category.toLowerCase()];
            if (catId && !labelIds.includes(catId)) {
                return false;
            }
        }

        // 6. Label filter
        if (filters.label) {
            const labelId = this.resolveLabelId(filters.label);
            if (!labelId || !labelIds.includes(labelId)) {
                return false;
            }
        }

        return true;
    },

    updateScopeHint(filters) {
        const hint = document.getElementById('filterScopeHint');
        if (!hint) return;
        const f = filters || this.get();
        const hasCachedResults =
            (Array.isArray(GmailCleaner.results) && GmailCleaner.results.length > 0) ||
            (Array.isArray(GmailCleaner.deleteResults) && GmailCleaner.deleteResults.length > 0);
        const show = this.hasActiveFilters(f) && hasCachedResults;
        hint.classList.toggle('hidden', !show);
    },

    onFilterChange() {
        const f = this.get();
        this.updateScopeHint(f);
        if (GmailCleaner.Scanner && typeof GmailCleaner.Scanner.applyFilters === 'function') {
            GmailCleaner.Scanner.applyFilters();
        }
        if (GmailCleaner.Delete && typeof GmailCleaner.Delete.applyFilters === 'function') {
            GmailCleaner.Delete.applyFilters();
        }
    },

    populateLabelDropdown(labels) {
        const select = document.getElementById('filterLabel');
        if (!select) return;

        // Keep the default option
        select.innerHTML = '<option value="">All labels</option>';

        // Add user labels
        if (labels && labels.length > 0) {
            labels.forEach(label => {
                const option = document.createElement('option');
                option.value = label.name;
                option.textContent = label.name;
                select.appendChild(option);
            });
        }
    },

    showBar(show) {
        const filterBar = document.getElementById('filterBar');
        const mainContent = document.querySelector('.main-content');

        if (filterBar) {
            if (show) {
                filterBar.classList.remove('hidden');
            } else {
                filterBar.classList.add('hidden');
            }
        }
        if (mainContent) {
            if (show) {
                mainContent.classList.add('with-filters');
            } else {
                mainContent.classList.remove('with-filters');
            }
        }
    }
};

// Global shortcut
function clearFilters() { GmailCleaner.Filters.clear(); }
