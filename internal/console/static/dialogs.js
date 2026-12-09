// Confirmation ownership is separate from modal presentation and focus management.
((root) => {
    function createConfirmation({ document, openModal, closeModal }) {
        return function confirmPremium(
            message,
            {
                title = 'Confirm Deletion',
                confirmLabel = 'Delete',
                warning = 'Deletion may create a recoverable delete marker when versioning is enabled. Explicit version deletion is permanent.',
            } = {},
        ) {
            return new Promise((resolve) => {
                const modal = document.getElementById('delete-modal');
                modal.cancelConfirmation?.();
                const msgEl = document.getElementById('delete-modal-msg');
                const confirmBtn = document.getElementById('confirm-delete-btn');

                msgEl.textContent = message;
                document.getElementById('delete-modal-title').textContent = title;
                document.getElementById('delete-modal-warning').textContent = warning;
                confirmBtn.textContent = confirmLabel;
                openModal('delete-modal');

                const handleConfirm = () => {
                    cleanup();
                    resolve(true);
                };

                const handleCancel = () => {
                    cleanup();
                    resolve(false);
                };

                const cleanup = () => {
                    modal.cancelConfirmation = null;
                    confirmBtn.removeEventListener('click', handleConfirm);
                    modal.querySelectorAll('[data-close="delete-modal"]').forEach((btn) => {
                        btn.removeEventListener('click', handleCancel);
                    });
                    modal.removeEventListener('click', handleOverlayClick);
                    closeModal('delete-modal');
                };

                const handleOverlayClick = (e) => {
                    if (e.target === modal) {
                        handleCancel();
                    }
                };

                modal.cancelConfirmation = handleCancel;
                confirmBtn.addEventListener('click', handleConfirm);
                modal.querySelectorAll('[data-close="delete-modal"]').forEach((btn) => {
                    btn.addEventListener('click', handleCancel);
                });
                modal.addEventListener('click', handleOverlayClick);
            });
        };
    }
    function createShareDialog({ api, openModal, expires, url, copy, showToast }) {
        let target = null;
        let generation = 0;

        async function refresh() {
            if (!target) return;
            const { bucket, key } = target;
            const request = ++generation;
            copy.disabled = true;
            url.value = 'Generating link…';
            try {
                const params = new URLSearchParams({ key, expires: expires.value, download: '1' });
                const response = await api(
                    'GET',
                    `/api/buckets/${bucket}/objects/presign?${params}`,
                );
                if (!response.ok) throw new Error('Failed to generate pre-signed link');
                const result = await response.json();
                if (request === generation) {
                    url.value = result.url;
                    copy.disabled = false;
                }
            } catch {
                if (request === generation) {
                    url.value = 'Failed to generate link';
                    showToast('Failed to generate pre-signed link', 'error');
                }
            }
        }

        expires.addEventListener('change', refresh);
        copy.addEventListener('click', async () => {
            url.select();
            try {
                await root.navigator.clipboard.writeText(url.value);
                showToast('Link copied to clipboard', 'success');
            } catch {
                showToast('Failed to copy link', 'error');
            }
        });

        return {
            open(bucket, key) {
                target = { bucket, key };
                expires.value = '3600';
                openModal();
                return refresh();
            },
            reset() {
                target = null;
                generation++;
                url.value = '';
                copy.disabled = true;
            },
        };
    }

    const dialogs = { createConfirmation, createShareDialog };
    if (typeof module !== 'undefined' && module.exports) module.exports = dialogs;
    else root.StivaDialogs = dialogs;
})(typeof window !== 'undefined' ? window : this);
