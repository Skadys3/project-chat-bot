/* ============================================================
   ЭХО Центра — клиентский скрипт
   ============================================================ */

/* ============================================================
   1. DOM-ЭЛЕМЕНТЫ
   ============================================================ */
function escapeHtml(value) {
    return String(value ?? '').replace(/[&<>"']/g, ch => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[ch]));
}

const api = window.api;

const exitbtn = document.getElementById('exitbtn');
const fileInput = document.getElementById('fileInput');
const filesInfo = document.getElementById('filesInfo');
const filesList = document.getElementById('filesList');
const clearFilesBtn = document.getElementById('clearFilesBtn');
const uploadProgress = document.getElementById('uploadProgress');
const uploadedCountSpan = document.getElementById('uploadedCount');
const totalCountSpan = document.getElementById('totalCount');

const ImportFileInput = document.getElementById('ImportFileInput');
const dropZoneImport = document.getElementById('dropZoneImport');
const exportBdBtn = document.getElementById('exportBdBtn');
const ImportUploadProgress = document.getElementById('ImportUploadProgress');
const ImportUploadedCount = document.getElementById('ImportUploadedCount');
const ImportTotalCount = document.getElementById('ImportTotalCount');

const selectedCounter = document.getElementById('selectedCounter');
const messageInput = document.getElementById('message');
const sendButton = document.getElementById('sendButton');
const addChatBtn = document.getElementById('addChatBtn');
const searchChatBtn = document.getElementById('searchChatBtn');
const editSearchChatBtn = document.getElementById('editSearchChatBtn');
const selectAllBtn = document.getElementById('selectAllBtn');

const unicid = document.getElementById('unicid');
const editText = document.getElementById('editText');
const editSendButton = document.getElementById('editSendButton');
const editCancleButton = document.getElementById('editCancleButton');

const editCard = document.getElementById('editCard');
const editFileInput = document.getElementById('editFileInput');
const editUploadProgress = document.getElementById('editUploadProgress');
const editUploadedCount = document.getElementById('editUploadedCount');
const editTotalCount = document.getElementById('editTotalCount');
const editFilesInfo = document.getElementById('editFilesInfo');
const editFilesList = document.getElementById('editFilesList');
const editClearFilesBtn = document.getElementById('editClearFilesBtn');

const selectErrorBtn = document.getElementById('selectErrorBtn');
const editChatButton = document.getElementById('editChatButton');
const editChatCancleButton = document.getElementById('editChatCancleButton');

const editChatCard = document.getElementById('editChatCard');
const editChatAddress = document.getElementById('editChatAddress');
const editChatUk = document.getElementById('editChatUk');
const editChatId = document.getElementById('editChatId');
const editChatStreet = document.getElementById('editChatStreet');
const editChatHouse = document.getElementById('editChatHouse');

const previewModal = document.getElementById('previewModal');
const previewText = document.getElementById('previewText');
const previewFiles = document.getElementById('previewFiles');
const closePreviewBtn = document.getElementById('closePreviewBtn');

const toastContainer = document.getElementById('toastContainer');

const scheduleToggle = document.getElementById('scheduleToggle');
const scheduleInput = document.getElementById('scheduleInput');
const scheduledAt = document.getElementById('scheduledAt');
const scheduledList = document.getElementById('scheduledList');

const confirmModal = document.getElementById('confirmModal');
const confirmMessage = document.getElementById('confirmMessage');
const confirmYesBtn = document.getElementById('confirmYesBtn');
const confirmNoBtn = document.getElementById('confirmNoBtn');

const settingsModal = document.getElementById('settingsModal');
const settingsBtn = document.getElementById('settingsBtn');
const closeSettingsBtn = document.getElementById('closeSettingsBtn');
const settingsDefaultDelay = document.getElementById('settingsDefaultDelay');
const settingsThemeToggle = document.getElementById('settingsThemeToggle');

const oldPassword = document.getElementById('oldPassword');
const newPassword = document.getElementById('newPassword');
const confirmPassword = document.getElementById('confirmPassword');
const pwdStrengthBar = document.getElementById('pwdStrengthBar');
const pwdStrengthText = document.getElementById('pwdStrengthText');
const changePasswordBtn = document.getElementById('changePasswordBtn');
const mustChangePassword = new URLSearchParams(window.location.search).get('must_change_password') === '1';

/* ============================================================
   2. ЧЕРНОВИК И ТЕМА
   ============================================================ */
function readStoredJSON(key, fallback, validate = () => true) {
    try {
        const raw = localStorage.getItem(key);
        if (raw === null) return fallback;
        const value = JSON.parse(raw);
        if (!validate(value)) throw new Error('invalid storage value');
        return value;
    } catch (_) {
        try { localStorage.removeItem(key); } catch (_) { }
        return fallback;
    }
}
let uploadedFiles = readStoredJSON('uploadedFiles', [], value => Array.isArray(value) && value.every(file => file && typeof file.hash === 'string' && typeof file.name === 'string' && typeof file.type === 'string' && Number.isFinite(file.size)));
let editUploadedFiles = [];

/* Постраничная история рассылок и список чатов. */
let messages = [];
let messagesTotal = 0;
let messagesLoading = false;
let loadedChats = [];
let chatTotal = 0;
let chatMaxRecipients = 5000;
let chatMaxRPS = 20;
let chatQuery = new URLSearchParams();
let selectedChatIds = new Set();
const MESSAGES_PAGE_SIZE = 50;
const CHATS_PAGE_SIZE = 1000;

const savedText = localStorage.getItem('draftText');
if (savedText) messageInput.value = savedText;
messageInput.addEventListener('input', () => { localStorage.setItem('draftText', messageInput.value); });

async function restoreFiles() {
    if (uploadedFiles.length === 0) return;
    try {
        const hashes = [...new Set(uploadedFiles.map(file => file.hash))];
        const valid = new Set();
        for (let offset = 0; offset < hashes.length; offset += 100) {
            const response = await api('/api/uploads/check', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ hashes: hashes.slice(offset, offset + 100) }) });
            const data = await response.json();
            if (!response.ok) throw new Error(data.error || 'Не удалось проверить вложения');
            (data.valid_hashes || []).forEach(hash => valid.add(hash));
        }
        const expired = uploadedFiles.length - uploadedFiles.filter(file => valid.has(file.hash)).length;
        uploadedFiles = uploadedFiles.filter(file => valid.has(file.hash)).map(file => ({ ...file, file: null, preview: null }));
        saveFilesToStorage();
        renderFilesList(filesList, filesInfo, uploadedFiles, removeUploadedFile);
        if (expired > 0) showStatus(`Удалено из черновика файлов с истёкшим сроком хранения: ${expired}`, 'info', 5000);
        else if (uploadedFiles.length > 0) showStatus(`Восстановлено ${uploadedFiles.length} файлов из черновика`, 'info', 3000);
    } catch (error) {
        renderFilesList(filesList, filesInfo, uploadedFiles, removeUploadedFile);
        showStatus(error.message || 'Не удалось восстановить вложения', 'error');
    }
}
restoreFiles();

function saveFilesToStorage() {
    try { localStorage.setItem('uploadedFiles', JSON.stringify(uploadedFiles.map(({ name, size, type, hash }) => ({ name, size, type, hash })))); }
    catch (_) { showStatus('Не удалось сохранить черновик вложений', 'error'); }
}

function revokeFilePreview(file) {
    if (file && typeof file.preview === 'string' && file.preview.startsWith('blob:')) URL.revokeObjectURL(file.preview);
    if (file) file.preview = null;
}
function releaseFilePreviews(files) { files.forEach(revokeFilePreview); }

function loadTheme() {
    const saved = localStorage.getItem('theme') || 'dark';
    document.documentElement.setAttribute('data-theme', saved);
}

/* ============================================================
   3. ВКЛАДКИ
   ============================================================ */
const tabBtns = document.querySelectorAll('.tab-btn');
const tabContents = {
    send: document.getElementById('tab-send'),
    messages: document.getElementById('tab-messages'),
    editor: document.getElementById('tab-editor'),
    scheduled: document.getElementById('tab-scheduled'),
    instruction: document.getElementById('tab-instruction')
};
const savedTab = localStorage.getItem('activeTab') || 'send';

function activateTab(tabId) {
    Object.entries(tabContents).forEach(([id, el]) => {
        if (!el) return;
        const active = id === tabId;
        el.classList.toggle('active', active);
        el.setAttribute('aria-hidden', active ? 'false' : 'true');
    });
    tabBtns.forEach(btn => {
        const active = btn.dataset.tab === tabId;
        btn.classList.toggle('active', active);
        btn.setAttribute('aria-selected', active ? 'true' : 'false');
    });
    localStorage.setItem('activeTab', tabId);
}

tabBtns.forEach(btn => {
    btn.addEventListener('click', () => {
        const tabId = btn.dataset.tab;
        if (tabContents[tabId]) activateTab(tabId);
    });
});
activateTab(savedTab);

/* ============================================================
   4. DRAG-AND-DROP ЗОНЫ ЗАГРУЗКИ
   ============================================================ */
function setupDropZone(dropZoneId, fileInputId) {
    const dropZone = document.getElementById(dropZoneId);
    const fileInput = document.getElementById(fileInputId);
    if (!dropZone || !fileInput) return;
    dropZone.addEventListener('click', () => fileInput.click());
    ['dragenter', 'dragover', 'dragleave', 'drop'].forEach(eventName => {
        dropZone.addEventListener(eventName, (e) => { e.preventDefault(); e.stopPropagation(); });
    });
    dropZone.addEventListener('dragenter', () => dropZone.classList.add('dragover'));
    dropZone.addEventListener('dragleave', () => dropZone.classList.remove('dragover'));
    dropZone.addEventListener('drop', (event) => {
        dropZone.classList.remove('dragover');
        const files = event.dataTransfer.files;
        if (files.length > 0) {
            fileInput.files = files;
            fileInput.dispatchEvent(new Event('change'));
        }
    });
}
setupDropZone('dropZoneSend', 'fileInput');
setupDropZone('dropZoneEdit', 'editFileInput');
setupDropZone('dropZoneImport', 'ImportFileInput');

/* ============================================================
   5. УТИЛИТЫ
   ============================================================ */
function showStatus(message, type = 'info', duration = 4000) {
    const toastEl = document.createElement('div');
    toastEl.className = `toast ${type}`;
    toastEl.setAttribute('role', 'status');
    toastEl.setAttribute('aria-live', 'polite');
    toastEl.innerHTML = `<span>${escapeHtml(message)}</span><button class="toast-close" aria-label="Закрыть уведомление">&times;</button>`;
    if (!toastContainer) return;
    toastContainer.appendChild(toastEl);
    toastEl.querySelector('.toast-close').addEventListener('click', () => {
        toastEl.style.animation = 'fadeOut 0.3s forwards';
        setTimeout(() => toastEl.remove(), 300);
    });
    setTimeout(() => {
        if (toastEl.parentNode) {
            toastEl.style.animation = 'fadeOut 0.3s forwards';
            setTimeout(() => toastEl.remove(), 300);
        }
    }, duration);
}

/* Модальные окна: фокус внутрь при открытии и возврат при закрытии. */
const modalFocusReturn = new Map();
function openModal(modal) {
    if (!modal) return;
    modalFocusReturn.set(modal, document.activeElement);
    modal.classList.add('show');
    const box = modal.querySelector('.modal-box');
    if (box) {
        box.setAttribute('tabindex', '-1');
        box.focus();
    }
}
function closeModal(modal) {
    if (!modal) return;
    modal.classList.remove('show');
    const previous = modalFocusReturn.get(modal);
    modalFocusReturn.delete(modal);
    if (previous && previous.isConnected && typeof previous.focus === 'function') previous.focus();
}

function translitText(text) {
    const map = { 'а': 'a', 'б': 'b', 'в': 'v', 'г': 'g', 'д': 'd', 'е': 'e', 'ё': 'e', 'ж': 'zh', 'з': 'z', 'и': 'i', 'й': 'y', 'к': 'k', 'л': 'l', 'м': 'm', 'н': 'n', 'о': 'o', 'п': 'p', 'р': 'r', 'с': 's', 'т': 't', 'у': 'u', 'ф': 'f', 'х': 'h', 'ц': 'c', 'ч': 'ch', 'ш': 'sh', 'щ': 'sch', 'ъ': '', 'ы': 'y', 'ь': '', 'э': 'e', 'ю': 'yu', 'я': 'ya' };
    return text.toLowerCase().split('').map(char => map[char] || char).join('');
}

function get_filetype_from_mimetype(mimeType) {
    const array = mimeType.split('/');
    if (!['image', 'audio', 'video'].includes(array[0])) array[0] = 'file';
    return array[0];
}

function updateSelectedCounter() {
    const count = document.querySelectorAll('.chat-checkbox:checked').length;
    selectedCounter.textContent = (`будет отправлено в: ${count}`);
}

function get_selected_chatid() {
    return [...document.querySelectorAll('.chat-checkbox:checked')].map(cb => cb.value);
}

function get_array_attachment_ids(files) { return files.filter(file => file.id).map(file => Number(file.id)); }
function get_array_files_type(files) { return files.map(file => file.type); }
function get_array_files_hashes(files) { return files.map(file => file.hash || '').filter(Boolean); }

function clearEditCard() {
    document.querySelectorAll('.unique-item.active').forEach(item => { if (item) item.classList.remove('active') });
    editCard.style.display = 'none';
    editText.value = '';
    unicid.value = '';
    editFileInput.value = '';
    releaseFilePreviews(editUploadedFiles);
    editUploadedFiles = [];
    renderFilesList(editFilesList, editFilesInfo, editUploadedFiles, removeUploadedEditFile);
}

function clearUploadedFiles() {
    releaseFilePreviews(uploadedFiles);
    uploadedFiles = [];
    fileInput.value = '';
    try { localStorage.removeItem('uploadedFiles'); } catch (_) { }
    renderFilesList(filesList, filesInfo, uploadedFiles, removeUploadedFile);
}

/* ============================================================
   6. РЕНДЕР СПИСКОВ
   ============================================================ */
function renderFilesList(listEl, infoEl, filesArray, removeCallback) {
    listEl.innerHTML = '';
    if (filesArray.length === 0) {
        infoEl.style.display = 'none';
        return;
    }

    filesArray.forEach((file, index) => {
        const li = document.createElement('li');
        li.draggable = true;
        li.dataset.index = index;

        const handle = document.createElement('span');
        handle.className = 'drag-handle';
        handle.innerHTML = '⠿';
        li.appendChild(handle);

        if (file.type && file.type.startsWith('image') && file.preview) {
            const img = document.createElement('img');
            img.src = file.preview;
            img.className = 'file-thumbnail';
            li.appendChild(img);
        }

        let sizeText = '';
        if (file.size) sizeText = file.size > 1024 * 512 ? `${(file.size / 1024 / 1024).toFixed(1)} МБ` : `${(file.size / 1024).toFixed(1)} КБ`;

        const infoDiv = document.createElement('div');
        infoDiv.className = 'file-name-wrapper';
        infoDiv.innerHTML = `
            <span class="file-name" title="${escapeHtml(file.name)}">${escapeHtml(file.name)}</span>
            <div class="file-meta">
                <span class="file-type">${escapeHtml(file.type || 'file')}</span>
                <span class="file-size">${sizeText}</span>
            </div>
        `;
        li.appendChild(infoDiv);

        const removeBtn = document.createElement('button');
        removeBtn.className = 'remove-file-btn';
        removeBtn.innerHTML = '✕';
        removeBtn.title = 'Удалить файл';
        removeBtn.addEventListener('click', (e) => {
            e.preventDefault(); e.stopPropagation();
            if (removeCallback) removeCallback(index);
        });
        li.appendChild(removeBtn);

        li.addEventListener('dragstart', (e) => {
            e.dataTransfer.effectAllowed = 'move';
            e.dataTransfer.setData('text/plain', index);
            setTimeout(() => li.classList.add('dragging'), 0);
        });
        li.addEventListener('dragend', () => {
            li.classList.remove('dragging');
            listEl.querySelectorAll('li').forEach(el => el.classList.remove('drag-over'));
        });
        li.addEventListener('dragover', (e) => {
            e.preventDefault(); e.dataTransfer.dropEffect = 'move'; li.classList.add('drag-over');
        });
        li.addEventListener('dragleave', () => li.classList.remove('drag-over'));
        li.addEventListener('drop', (e) => {
            e.preventDefault(); li.classList.remove('drag-over');
            const fromIndex = parseInt(e.dataTransfer.getData('text/plain'));
            const toIndex = index;
            if (fromIndex !== toIndex && !isNaN(fromIndex)) {
                const [movedFile] = filesArray.splice(fromIndex, 1);
                filesArray.splice(toIndex, 0, movedFile);
                if (filesArray === uploadedFiles) saveFilesToStorage();
                renderFilesList(listEl, infoEl, filesArray, removeCallback);
            }
        });
        listEl.appendChild(li);
    });
    infoEl.style.display = 'block';
}

function renderChatsList(chats) {
    if (chats.length === 0) {
        chatsList.innerHTML = '<div class="migrated-style-97">Нет чатов. Добавьте первый.</div>';
        const paginationInfo = document.getElementById('chatsPaginationInfo');
        if (paginationInfo) paginationInfo.textContent = `Показано 0 из ${chatTotal}`;
        updateSelectedCounter();
        return;
    }
    chatsList.innerHTML = '';
    chats.forEach(chat => {
        const div = document.createElement('div');
        div.className = 'chat-item';
        div.title = `Нажмите, чтобы выбрать чат: ${chat.address}`;
        div.style.cursor = 'pointer';

        const html = `<label class="migrated-style-98">
                    <div class="migrated-style-99">
                        <input type="checkbox" value="${escapeHtml(chat.id)}" class="chat-checkbox" title="Поставить галочку">
                        <div class="migrated-style-100">
                            <span class="migrated-style-101">${escapeHtml(chat.address)}</span>
                            <p class="migrated-style-102">${escapeHtml(chat.uk)}</p>
                        </div>
                    </div>
                    <small class="migrated-style-103">(${escapeHtml(chat.id)})</small>
                </label>`

        div.innerHTML = html;
        const checkbox = div.querySelector('.chat-checkbox');
        checkbox.checked = selectedChatIds.has(String(chat.id));
        div.style.background = checkbox.checked ? 'rgba(88,166,255,0.15)' : '';
        chatsList.appendChild(div);

        div.addEventListener('click', () => {
            const checkbox = div.querySelector('.chat-checkbox');
            if (checkbox) {
                div.style.background = checkbox.checked ? 'rgba(88,166,255,0.15)' : '';
                if (checkbox.checked && !selectedChatIds.has(String(checkbox.value)) && selectedChatIds.size >= chatMaxRecipients) {
                    checkbox.checked = false; div.style.background = ''; showStatus(`Достигнут лимит ${chatMaxRecipients} выбранных чатов`, 'error');
                    return;
                }
                if (checkbox.checked) selectedChatIds.add(String(checkbox.value));
                else selectedChatIds.delete(String(checkbox.value));
                updateSelectedCounter();
            }
        });
    });
    const paginationInfo = document.getElementById('chatsPaginationInfo');
    if (paginationInfo) paginationInfo.textContent = `Показано ${chats.length} из ${chatTotal}${chatTotal > chatMaxRecipients ? ` · Лимит рассылки: ${chatMaxRecipients}` : ''}`;
    const oldMore = document.getElementById('loadMoreChatsBtn');
    if (oldMore) oldMore.remove();
    if (chats.length < chatTotal) {
        const more = document.createElement('button');
        more.type = 'button'; more.id = 'loadMoreChatsBtn'; more.className = 'btn btn-outline load-more-button';
        more.textContent = 'Загрузить ещё'; more.addEventListener('click', () => loadNextChatPage());
        chatsList.appendChild(more);
    }
    updateSelectedCounter();
}

function renderEditChatsList(chats, error = []) {
    if (chats.length === 0) {
        editChatsList.innerHTML = '<div class="migrated-style-104">Нет чатов. Добавьте первый.</div>';
        return;
    }
    editChatsList.innerHTML = '';
    chats.forEach(chat => {
        const include = error.find(id => id == chat.id);

        if (error.length === 0) {
            const div = document.createElement('div');
            div.className = 'edit-item';
            div.dataset.chat = JSON.stringify(chat);
            div.dataset.id = chat.id;
            div.title = `Нажмите, чтобы отредактировать: ${chat.address}`;
            div.style.cursor = 'pointer';

            div.innerHTML = `<div class="migrated-style-105">
                        <div class="migrated-style-106">
                            <div class="migrated-style-107">
                                <span class="migrated-style-108">${escapeHtml(chat.address)}</span>
                                <p class="migrated-style-109">${escapeHtml(chat.uk)}</p>
                                <small class="migrated-style-110">(${escapeHtml(chat.id)})</small>
                            </div>
                        </div>
                        <div class="migrated-style-111">
                            <button class="btn btn-danger delete-chat-btn migrated-style-112" data-id="${escapeHtml(chat.id)}" title="Удалить этот чат">Удалить</button>
                            <a href="https://web.max.ru/${encodeURIComponent(chat.id)}" target="_blank" rel="noopener noreferrer" class="btn btn-outline migrated-style-113" title="Открыть чат в MAX">Перейти</a>
                        </div>
                    </div>`

            editChatsList.appendChild(div);
        } else if (include) {
            const div = document.createElement('div');
            div.className = 'edit-item';
            div.dataset.chat = JSON.stringify(chat);
            div.dataset.id = chat.id;
            div.title = `Чат с ошибкой: ${chat.address}`;
            div.style.cursor = 'pointer';

            div.innerHTML = `<div class="migrated-style-114">
                        <div class="migrated-style-115">
                            <div class="migrated-style-116">
                                <span class="migrated-style-117">${escapeHtml(chat.address)}</span>
                                <p class="migrated-style-118">${escapeHtml(chat.uk)}</p>
                                <small class="migrated-style-119">(${escapeHtml(chat.id)})</small>
                                <small class="migrated-style-120">Бота нет в чате</small>
                            </div>
                        </div>
                        <div class="migrated-style-121">
                            <button class="btn btn-danger delete-chat-btn migrated-style-122" data-id="${escapeHtml(chat.id)}" title="Удалить этот чат">Удалить</button>
                            <a href="https://web.max.ru/${encodeURIComponent(chat.id)}" target="_blank" rel="noopener noreferrer" class="btn btn-outline migrated-style-123" title="Открыть чат в MAX">Перейти</a>
                        </div>
                    </div>`

            editChatsList.appendChild(div);
        }
    });

    document.querySelectorAll('.edit-item').forEach(item => {
        item.addEventListener('click', () => {
            document.querySelectorAll('.edit-item.active').forEach(item => { if (item) item.classList.remove('active') });
            item.classList.add('active');
            const chat = JSON.parse(item.dataset.chat);
            editChatCard.style.display = 'block';
            editChatAddress.value = chat.address;
            editChatUk.value = chat.uk;
            editChatId.value = chat.id;
            editChatStreet.value = chat.street;
            editChatHouse.value = chat.house;
        });
    });

    document.querySelectorAll('.delete-chat-btn').forEach(btn => {
        btn.addEventListener('click', async (e) => {
            e.stopPropagation();
            const id = btn.dataset.id;
            showConfirm('Удалить этот чат из базы данных?', async () => {
                try {
                    const response = await api('/db/delete_chat', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ chatid: id }) });
                    const data = await response.json();
                    if (data.success) {
                        showStatus('Чат удален успешно', 'success');
                        loadMessages(); loadChats();
                    } else { showStatus('' + data.error, 'error'); }
                } catch (err) { showStatus('Ошибка сети', 'error'); }
            });
        });
    });
}

function renderMessagesList(messages) {
    messagesList.innerHTML = '';
    if (!messages || messages.length === 0) {
        messagesList.innerHTML = '<p class="migrated-style-124">В истории нет сообщений</p>';
        return;
    }
    messages.forEach(msg => {
        const div = document.createElement('div');
        div.className = 'unique-item';
        div.title = 'Нажмите, чтобы отредактировать это сообщение';
        div.style.cursor = 'pointer';

        div.addEventListener('click', () => {
            document.querySelectorAll('.unique-item.active').forEach(item => { if (item) item.classList.remove('active') });
            div.classList.add('active');
            editText.value = msg.text;
            unicid.value = msg.unic_id;
            editCard.style.display = 'block';

            editUploadedFiles = [];
            if (msg.attachments) {
                msg.attachments.forEach(file => {
                    editUploadedFiles.push({ id: file.id, type: file.type, name: file.name, size: file.size, unic_id: msg.unic_id });
                });
            }
            renderFilesList(editFilesList, editFilesInfo, editUploadedFiles, removeUploadedEditFile);
            editFileInput.value = '';
        });

        let html = `<div class="migrated-style-125">
            <div class="migrated-style-126">
                <div class="migrated-style-127">${escapeHtml(msg.text)}</div>`;
        if (msg.attachments && msg.attachments.length > 0) {
            html += `<div class="migrated-style-128">📎 Вложений: ${msg.attachments.length} (${msg.attachments.map(a => escapeHtml(a.name)).join(', ')})</div>`;
        } else {
            html += `<div class="migrated-style-129">Без вложений</div>`;
        }
        html += `<div class="migrated-style-130">Создано: ${escapeHtml(msg.date)}</div>
            </div>
            <div class="migrated-style-131">
                <button class="btn btn-danger delete-unique-btn migrated-style-132" data-id="${escapeHtml(msg.unic_id)}" title="Удалить это сообщение из всех чатов">Удалить</button>
            </div>
        </div>`;
        div.innerHTML = html;
        messagesList.appendChild(div);
    });

    document.querySelectorAll('.delete-unique-btn').forEach(btn => {
        btn.addEventListener('click', async (e) => {
            e.stopPropagation();
            const id = Number(btn.dataset.id);
            if (hasPendingMessageOperation(id)) { showStatus('Для этой записи уже выполняется операция', 'error', 6000); return; }
            showConfirm('Удалить это сообщение из всех чатов?', async () => {
                try {
                    const response = await api('/api/delete-message', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ unic_id: id }) });
                    const data = await response.json();
                    if (data.success) {
                        saveMessageOperation(data.id, id, 'delete');
                        showStatus('Операция удаления поставлена в очередь', 'success');
                    } else { showStatus('' + data.error, 'error'); }
                } catch (err) { showStatus('Ошибка сети', 'error'); }
            });
        });
    });

    if (messages.length < messagesTotal) {
        const moreBtn = document.createElement('button');
        moreBtn.className = 'btn btn-secondary';
        moreBtn.classList.add('load-more-button');
        moreBtn.textContent = 'Показать ещё';
        moreBtn.addEventListener('click', () => loadMessages(false));
        messagesList.appendChild(moreBtn);
    }
}

function removeUploadedFile(index) {
    revokeFilePreview(uploadedFiles[index]);
    uploadedFiles.splice(index, 1);
    renderFilesList(filesList, filesInfo, uploadedFiles, removeUploadedFile);
    saveFilesToStorage();
}

function removeUploadedEditFile(index) {
    revokeFilePreview(editUploadedFiles[index]);
    editUploadedFiles.splice(index, 1);
    renderFilesList(editFilesList, editFilesInfo, editUploadedFiles, removeUploadedEditFile);
}

/* ============================================================
   7. API-ЗАПРОСЫ
   ============================================================ */
async function loadChatPage(offset = 0, reset = true) {
    try {
        const params = new URLSearchParams(chatQuery);
        params.set('limit', String(CHATS_PAGE_SIZE)); params.set('offset', String(offset));
        const response = await api(`/db/get_search?${params.toString()}`);
        const data = await response.json();
        if (!response.ok) throw new Error(data.error || 'Не удалось загрузить чаты');
        const page = data.chats || [];
        loadedChats = reset ? page : loadedChats.concat(page);
        chatTotal = Number(data.total) || 0;
        chatMaxRecipients = Number(data.max_recipients) || chatMaxRecipients;
        chatMaxRPS = Number(data.max_rps) || chatMaxRPS;
        renderChatsList(loadedChats);
    } catch (error) { chatsList.innerHTML = '<div class="migrated-style-133">Ошибка загрузки чатов</div>'; showStatus(error.message, 'error'); }
}
async function loadChats() { chatQuery = new URLSearchParams(); selectedChatIds.clear(); await loadChatPage(0, true); }
async function loadNextChatPage() { await loadChatPage(loadedChats.length, false); }

async function loadMessages(reset = true) {
    if (messagesLoading) return;
    messagesLoading = true;
    try {
        const offset = reset ? 0 : messages.length;
        const response = await api(`/db/get_messages?limit=${MESSAGES_PAGE_SIZE}&offset=${offset}`);
        const data = await response.json();
        if (!response.ok) throw new Error(data.error || 'Ошибка загрузки сообщений');
        const page = data.messages || [];
        messagesTotal = Number(data.total) || 0;
        messages = reset ? page : messages.concat(page);
        renderMessagesList(messages);
    } catch (error) {
        messagesList.innerHTML = '<div class="migrated-style-134">Ошибка загрузки сообщений</div>';
    } finally {
        messagesLoading = false;
    }
}

function chatSearchParams(ids) {
    const params = new URLSearchParams();
    const filters = {
        chatid: document.getElementById(ids.chatid).value.trim(),
        street: document.getElementById(ids.street).value.trim(),
        house: document.getElementById(ids.house).value.trim(),
        uk: document.getElementById(ids.uk).value.trim()
    };
    Object.entries(filters).forEach(([key, value]) => { if (value) params.set(key, value); });
    return params;
}

async function loadSearchChats() {
    chatQuery = chatSearchParams({
        chatid: 'searchChatId', street: 'searchChatAddress', house: 'searchChatHouse', uk: 'searchChatUk'
    });
    selectedChatIds.clear();
    await loadChatPage(0, true);
}

async function loadEditSearchChats(error = []) {
    if (!Array.isArray(error)) error = [];
    let params = new URLSearchParams();
    if (error.length > 0) {
        selectErrorBtn.style.display = 'block';
    } else {
        selectErrorBtn.style.display = 'none';
        params = chatSearchParams({
            chatid: 'editSearchChatId', street: 'editSearchChatAddress', house: 'editSearchChatHouse', uk: 'editSearchChatUk'
        });
    }

    try {
        const response = await api(`/db/get_search?${params.toString()}`);
        const data = await response.json();
        const editChats = data.chats || [];
        renderEditChatsList(editChats, error);
        editChatCard.style.display = 'none';
    } catch (err) { editChatsList.innerHTML = '<div class="migrated-style-135">Ошибка загрузки чатов</div>'; }
}

async function add_chat(chatid, street, address, house, uk) {
    try {
        const response = await api('/db/add_chat', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ chatid, street, address, house, uk }) });
        const result = await response.json();
        if (result.success && result.add) showStatus('Чат добавлен успешно', 'success');
        else if (result.success && !result.add) showStatus('Чат уже существует', 'info');
        else showStatus('' + result.error, 'error');
    } catch (error) { showStatus('Нет соединения с сервером', 'error'); }
}

async function edit_chat(chatid, street, address, house, uk) {
    try {
        const response = await api('/db/edit_chat', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ chatid, street, address, house, uk }) });
        const result = await response.json();
        if (result.success) showStatus('Чат изменен успешно', 'success');
        else showStatus('' + result.error, 'error');
    } catch (error) { showStatus('Нет соединения с сервером', 'error'); }
}

/* ============================================================
   8. ЗАГРУЗКА ФАЙЛОВ
   ============================================================ */
const MAX_FILE_SIZE = { image: 50 * 1024 * 1024, video: 250 * 1024 * 1024, file: 4 * 1024 * 1024 * 1024, audio: 256 * 1024 * 1024, xlsx: 250 * 1024 * 1024 };

function uploadFileWithProgress(file, fileName, onProgress) {
    return new Promise((resolve, reject) => {
        const send = async retry => {
            const xhr = new XMLHttpRequest();
            xhr.open('POST', '/api/upload_file'); xhr.withCredentials = true;
            try { xhr.setRequestHeader('X-CSRF-Token', await getCsrfToken(Boolean(retry))); }
            catch (error) { reject(error); return; }
            xhr.upload.onprogress = e => { if (e.lengthComputable && onProgress) onProgress(e.loaded, e.total); };
            xhr.upload.onload = () => onProgress && onProgress(file.size, file.size);
            xhr.onload = () => {
                let data = {}; try { data = JSON.parse(xhr.responseText); } catch (_) { }
                if (xhr.status === 403 && !retry && data.code === 'csrf_invalid') { send(true); return; }
                if (xhr.status === 401) { window.location.assign('/login'); reject(new Error('Требуется войти в систему')); return; }
                if (xhr.status < 200 || xhr.status >= 300) { reject(new Error(data.error || (xhr.status === 413 ? 'Файл слишком большой.' : xhr.status === 429 ? 'Слишком много запросов.' : xhr.status >= 500 ? 'Сервис временно недоступен.' : `Ошибка загрузки (${xhr.status}).`))); return; }
                resolve(data);
            };
            xhr.onerror = () => reject(new Error('Сеть недоступна. Проверьте подключение.'));
            const formData = new FormData(); formData.append('file', file, fileName); xhr.send(formData);
        };
        send(false);
    });
}

async function uploadFile() {
    const files = Array.from(fileInput.files);
    if (files.length === 0) return showStatus('Выберите хотя бы один файл', 'error');

    const oversized = files.filter(f => f.size > MAX_FILE_SIZE[get_filetype_from_mimetype(f.type)]);
    if (oversized.length > 0) return showStatus(`Файлы превышают лимит`, 'error');

    sendButton.disabled = true;
    document.getElementById('dropZoneSend').classList.add('disabled');
    uploadProgress.style.display = 'block';

    const totalBytes = files.reduce((sum, f) => sum + f.size, 0);
    const perFileLoaded = new Array(files.length).fill(0);
    const uploadBar = document.getElementById('uploadBar');

    function updateBar() {
        const loadedBytes = perFileLoaded.reduce((a, b) => a + b, 0);
        const percent = totalBytes > 0 ? Math.round((loadedBytes / totalBytes) * 100) : 0;
        const allBytesSent = files.every((f, idx) => perFileLoaded[idx] >= f.size);

        if (allBytesSent && totalBytes > 0) {
            uploadBar.style.width = '100%'; uploadBar.setAttribute('aria-valuenow', '100'); uploadBar.classList.add('pulse');
            uploadedCountSpan.textContent = '—'; totalCountSpan.textContent = 'Обработка на сервере…';
        } else {
            uploadBar.style.width = percent + '%'; uploadBar.setAttribute('aria-valuenow', String(percent)); uploadBar.classList.remove('pulse');
            uploadedCountSpan.textContent = (loadedBytes / 1024 / 1024).toFixed(1);
            totalCountSpan.textContent = (totalBytes / 1024 / 1024).toFixed(1) + ' МБ';
        }
    }

    updateBar();
    const newFiles = [];
    let i = 0;

    for (const file of files) {
        if (file) {
            const trans_name = translitText(file.name);
            try {
                const result = await uploadFileWithProgress(file, trans_name, (loaded) => {
                    perFileLoaded[i] = loaded; updateBar();
                });
                if (result.success == true) {
                    let preview = null;
                    if (file.type.startsWith('image/') || file.type.startsWith('video/')) preview = URL.createObjectURL(file);
                    newFiles.push({ type: get_filetype_from_mimetype(file.type), name: trans_name, size: file.size, preview: preview, file: file, hash: result.hash || '' });
                } else { showStatus(`❌ ${result.file}`, 'error'); }
                perFileLoaded[i] = file.size; updateBar();
            } catch (err) { perFileLoaded[i] = file.size; updateBar(); }
            i++;
        }
    }

    uploadedFiles.push(...newFiles);
    renderFilesList(filesList, filesInfo, uploadedFiles, removeUploadedFile);
    saveFilesToStorage();

    sendButton.disabled = false;
    document.getElementById('dropZoneSend').classList.remove('disabled');
    uploadProgress.style.display = 'none';
    uploadBar.classList.remove('pulse'); uploadBar.style.width = '0%'; uploadBar.setAttribute('aria-valuenow', '0');

    if (newFiles.length > 0) showStatus(`✅ Загружено файлов: ${newFiles.length}`, 'success');
    else showStatus('❌ Ни один файл не загружен', 'error');
}

async function uploadEditFile() {
    const files = Array.from(editFileInput.files);
    if (files.length === 0) return showStatus('❌ Выберите хотя бы один файл', 'error');

    const oversized = files.filter(f => f.size > MAX_FILE_SIZE[get_filetype_from_mimetype(f.type)]);
    if (oversized.length > 0) return showStatus(`❌ Файлы превышают лимит`, 'error');

    editSendButton.disabled = true;
    document.getElementById('dropZoneEdit').classList.add('disabled');
    editUploadProgress.style.display = 'block';

    const totalBytes = files.reduce((sum, f) => sum + f.size, 0);
    const perFileLoaded = new Array(files.length).fill(0);
    const editUploadBar = document.getElementById('editUploadBar');

    function updateEditBar() {
        const loadedBytes = perFileLoaded.reduce((a, b) => a + b, 0);
        const percent = totalBytes > 0 ? Math.round((loadedBytes / totalBytes) * 100) : 0;
        const allBytesSent = files.every((f, idx) => perFileLoaded[idx] >= f.size);

        if (allBytesSent && totalBytes > 0) {
            editUploadBar.style.width = '100%'; editUploadBar.setAttribute('aria-valuenow', '100'); editUploadBar.classList.add('pulse');
            editUploadedCount.textContent = '—'; editTotalCount.textContent = 'Обработка…';
        } else {
            editUploadBar.style.width = percent + '%'; editUploadBar.setAttribute('aria-valuenow', String(percent)); editUploadBar.classList.remove('pulse');
            editUploadedCount.textContent = (loadedBytes / 1024 / 1024).toFixed(1);
            editTotalCount.textContent = (totalBytes / 1024 / 1024).toFixed(1) + ' МБ';
        }
    }

    updateEditBar();
    const newFiles = [];
    let i = 0;

    for (const file of files) {
        if (file) {
            const trans_name = translitText(file.name);
            try {
                const result = await uploadFileWithProgress(file, trans_name, (loaded) => { perFileLoaded[i] = loaded; updateEditBar(); });
                if (result.success == true) {
                    let preview = null;
                    if (file.type.startsWith('image/') || file.type.startsWith('video/')) preview = URL.createObjectURL(file);
                    newFiles.push({ type: get_filetype_from_mimetype(file.type), name: trans_name, size: file.size, preview: preview, file: file, hash: result.hash || '' });
                }
                perFileLoaded[i] = file.size; updateEditBar();
            } catch (err) { perFileLoaded[i] = file.size; updateEditBar(); }
            i++;
        }
    }

    editUploadedFiles.push(...newFiles);
    renderFilesList(editFilesList, editFilesInfo, editUploadedFiles, removeUploadedEditFile);

    editSendButton.disabled = false;
    document.getElementById('dropZoneEdit').classList.remove('disabled');
    editUploadProgress.style.display = 'none';
    editUploadBar.classList.remove('pulse'); editUploadBar.style.width = '0%'; editUploadBar.setAttribute('aria-valuenow', '0');

    if (newFiles.length > 0) showStatus(`✅ Загружено файлов: ${newFiles.length}`, 'success');
}

async function importExcelFile() {
    const files = Array.from(ImportFileInput.files);
    if (files.length !== 1) return showStatus('❌ Импортируйте не больше 1 файла', 'error');

    exportBdBtn.disabled = true; dropZoneImport.classList.add('disabled');
    ImportUploadProgress.style.display = 'block';
    ImportTotalCount.textContent = files.length; ImportUploadedCount.textContent = '0';

    const file = files[0];
    try {
        // Сначала предпросмотр: сервер считает added/updated, но не пишет.
        const previewForm = new FormData(); previewForm.append('file', file); previewForm.append('confirm', 'false');
        const previewResp = await api('/api/import/excel', { method: 'POST', body: previewForm });
        const preview = await previewResp.json().catch(() => ({}));
        if (!previewResp.ok || preview.success === false) {
            showStatus(`❌ ${preview.error || 'Ошибка чтения файла'}`, 'error');
        } else {
            showConfirm(`Импортировать ${preview.rows} строк: добавить ${preview.added}, обновить ${preview.updated}?`, async () => {
                // Подтверждение: повторяем тот же файл с confirm=true.
                const applyForm = new FormData(); applyForm.append('file', file); applyForm.append('confirm', 'true');
                try {
                    const resp = await api('/api/import/excel', { method: 'POST', body: applyForm });
                    const data = await resp.json().catch(() => ({}));
                    if (!resp.ok || data.success === false) showStatus(`❌ ${data.error || 'Ошибка импорта'}`, 'error');
                    else showStatus(`✅ Импортировано строк: ${data.rows} (добавлено ${data.added}, обновлено ${data.updated})`, 'success');
                } catch (err) { showStatus('❌ Нет соединения с сервером', 'error'); }
            });
        }
    } catch (err) { console.error(err); showStatus('❌ Нет соединения с сервером', 'error'); }

    ImportUploadedCount.textContent = '1'; const importBar = document.getElementById('ImportUploadBar'); importBar.style.width = '100%'; importBar.setAttribute('aria-valuenow', '100');
    exportBdBtn.disabled = false; dropZoneImport.classList.remove('disabled'); ImportUploadProgress.style.display = 'none';
}

function exportExcelFile() { window.location.href = `/api/export/excel?table=chats`; }

/* ============================================================
   9. ОТПРАВКА / РЕДАКТИРОВАНИЕ СООБЩЕНИЙ
   ============================================================ */
async function sendMessage(chatId, text, hashes) {
    const delay = getDefaultDelay();
    const data = { chatid: chatId, text: text, hashes: hashes || [], delay: delay };

    sendButton.disabled = true; selectAllBtn.disabled = true;
    try {
        const result = await runTask('/api/send-message', data);
        if (result.success) {
            clearUploadedFiles();
            showStatus(`✅ Рассылка запущена (${result.count} чатов)`, 'success', 6000);
        } else {
            showStatus('❌ ' + result.error, 'error', 30000);
        }
    } catch (error) { showStatus('❌ Нет соединения с сервером', 'error'); }
    sendButton.disabled = false; selectAllBtn.disabled = false;
}

async function editMessage(message, unic_id, keep_attachment_ids, hashes) {
    if (hasPendingMessageOperation(unic_id)) { showStatus('Для этой записи уже выполняется операция', 'error', 6000); return; }
    const data = { unic_id, text: message, keep_attachment_ids, hashes: hashes || [] };
    editSendButton.disabled = true;
    try {
        const result = await runTask('/api/edit-message', data);
        if (result.success) { saveMessageOperation(result.id, unic_id, 'edit'); showStatus('Операция редактирования поставлена в очередь', 'success'); }
        else showStatus('❌ ' + result.error, 'error');
    } catch (error) { showStatus('❌ Нет соединения с сервером', 'error'); }
    editSendButton.disabled = false;
}

/* ============================================================
   10. ПРЕДПРОСМОТР
   ============================================================ */
marked.use({ extensions: [{
    name: 'underline', level: 'inline', start(src) { return src.indexOf('++'); },
    tokenizer(src) {
        const match = /^\+\+(.+?)\+\+/.exec(src);
        if (match) return { type: 'underline', raw: match[0], text: match[1] };
    },
    renderer(token) { return `<u>${token.text}</u>`; }
}] });

function renderMessageText(text) {
    if (markdownToggle && markdownToggle.checked) {
        return DOMPurify.sanitize(marked.parse(text || ''));
    }
    return escapeHtml(text || '').replace(/\r?\n/g, '<br>');
}

function showPreview(message_text, message_files) {
    const text = message_text.value.trim();
    const files = message_files.slice();

    const previewTextEl = document.getElementById('previewText');
    const previewFilesEl = document.getElementById('previewFiles');

    previewTextEl.innerHTML = ''; previewFilesEl.innerHTML = '';

    const isMedia = (file) => {
        if (!file.preview) return false;
        const t = file.type || '';
        return t === 'image' || t.startsWith('image/') || t === 'video' || t.startsWith('video/');
    };

    const mediaFiles = files.filter(isMedia);
    const otherFiles = files.filter(f => !isMedia(f));

    if (mediaFiles.length > 0) {
        const grid = document.createElement('div');
        grid.className = 'max-image-grid';
        if (mediaFiles.length === 1) grid.classList.add('single-img');

        mediaFiles.forEach(file => {
            const t = file.type || '';
            const box = document.createElement('div');
            box.className = 'max-media-box';

            if (t === 'video' || t.startsWith('video/')) {
                const video = document.createElement('video');
                video.src = file.preview; video.controls = true; video.preload = 'metadata';
                video.addEventListener('loadedmetadata', () => { video.currentTime = 0.1; });
                box.appendChild(video);
            } else {
                const imgEl = document.createElement('img');
                imgEl.src = file.preview;
                box.appendChild(imgEl);
            }
            grid.appendChild(box);
        });
        previewFilesEl.appendChild(grid);
    }

    if (otherFiles.length > 0) {
        otherFiles.forEach(file => {
            const div = document.createElement('div');
            div.className = 'max-attachment-item';
            const icon = document.createElement('span');
            icon.className = 'max-file-icon';
            if (file.type === 'audio' || (file.type && file.type.startsWith('audio/'))) icon.textContent = '🎵';
            else icon.textContent = '📄';
            div.appendChild(icon);

            const nameSpan = document.createElement('span');
            nameSpan.className = 'max-file-name';
            nameSpan.textContent = file.name;
            div.appendChild(nameSpan);

            const sizeSpan = document.createElement('span');
            sizeSpan.className = 'max-file-size';
            sizeSpan.textContent = file.size ? (`${(file.size / 1024 / 1024).toFixed(1)} МБ`) : '';
            div.appendChild(sizeSpan);

            previewFilesEl.appendChild(div);
        });
    }

    if (text) {
        const renderedHtml = renderMessageText(text);
        const markdown = document.createElement('markdown');
        markdown.innerHTML = renderedHtml;
        previewTextEl.appendChild(markdown);
    } else if (files.length === 0) {
        previewTextEl.innerHTML = '(пустое сообщение)';
    }
    openModal(previewModal);
}

function closePreview() { closeModal(previewModal); }

/* ============================================================
   11. АВТАРИЗАЦИЯ
   ============================================================ */
async function logout() {
    // Черновик и список файлов не должны переживать выход из аккаунта.
    releaseFilePreviews(uploadedFiles); releaseFilePreviews(editUploadedFiles);
    try { localStorage.removeItem('draftText'); localStorage.removeItem('uploadedFiles'); } catch (e) { }
    try {
        const resp = await api('/api/logout', { method: 'POST', credentials: 'same-origin', headers: { 'Accept': 'application/json' } });
        if (!resp.ok) { const data = await resp.json().catch(() => ({})); throw new Error(data.error || ('HTTP ' + resp.status)); }
    } catch (err) { console.error('Ошибка выхода:', err.message); }
    window.location.href = '/login';
}

/* ============================================================
   12. ГЛОБАЛЬНЫЙ SSE (СЕРВЕРНЫЕ СОБЫТИЯ)
   ============================================================ */
function showProgress() { document.getElementById('progress-box').style.display = 'block'; }
function hideProgress(delay = 2000) {
    setTimeout(() => { document.getElementById('progress-box').style.display = 'none'; }, delay);
}

let currentBroadcastId = 0;
let currentMessageOperationId = 0;

function savedMessageOperations() {
    try { const value = JSON.parse(localStorage.getItem('messageOperations') || '{}'); return value && typeof value === 'object' ? value : {}; }
    catch (_) { localStorage.removeItem('messageOperations'); return {}; }
}
function saveMessageOperation(id, unicId, task) {
    const items = savedMessageOperations(); items[String(id)] = { id: Number(id), unic_id: Number(unicId), task };
    localStorage.setItem('messageOperations', JSON.stringify(items));
}
function forgetMessageOperation(id) {
    const items = savedMessageOperations(); delete items[String(id)]; localStorage.setItem('messageOperations', JSON.stringify(items));
}
function hasPendingMessageOperation(unicId) {
    return Object.values(savedMessageOperations()).some(item => Number(item.unic_id) === Number(unicId));
}
async function restoreMessageOperations() {
    for (const item of Object.values(savedMessageOperations())) {
        try {
            const resp = await api(`/api/message-operation?id=${encodeURIComponent(item.id)}`);
            if (!resp.ok) { forgetMessageOperation(item.id); continue; }
            const data = await resp.json();
            if (!data.success) { forgetMessageOperation(item.id); continue; }
            const op = data.operation;
            if (['pending', 'running'].includes(op.status) || op.status === 'partial' || op.status === 'failed') {
                currentMessageOperationId = Number(op.id); showProgress();
                updateProgress({ type: ['partial', 'failed'].includes(op.status) ? 'error' : 'progress', task: op.kind, id: op.id, current: op.current, total: op.total, failed: op.failed, status: op.status, message: ['partial', 'failed'].includes(op.status) ? 'Операция завершилась с ошибками' : `Выполняется: ${op.current} из ${op.total}` });
                renderMessageOperationErrors(data.targets || []);
            } else { forgetMessageOperation(item.id); }
        } catch (_) { /* Keep the id for the next page load. */ }
    }
}
function renderMessageOperationErrors(targets) {
    const list = document.getElementById('progress-errors');
    if (!list) return;
    const failed = targets.filter(target => target.status === 'error');
    list.replaceChildren(); list.style.display = failed.length ? 'block' : 'none';
    failed.forEach(target => { const li = document.createElement('li'); li.textContent = `${target.mid}: ${target.error || 'ошибка обработки'}`; list.appendChild(li); });
}

function renderProgressActions(ev) {
    const cancelBtn = document.getElementById('progress-cancel-btn');
    const retryBtn = document.getElementById('progress-retry-btn');
    if (!cancelBtn || !retryBtn) return;

    const isBroadcast = ev.task === 'send' || ev.task === 'schedule';
    const finished = ev.type === 'done' || ev.type === 'error';
    const failed = Number(ev.failed) || 0;

    const isMessageOperation = ev.task === 'edit' || ev.task === 'delete';
    const showCancel = (isBroadcast && !finished && currentBroadcastId > 0) || (isMessageOperation && !finished && currentMessageOperationId > 0);
    const showRetry = (isBroadcast && finished && currentBroadcastId > 0 && failed > 0) || (isMessageOperation && finished && currentMessageOperationId > 0 && failed > 0);

    cancelBtn.style.display = showCancel ? 'inline-flex' : 'none';
    retryBtn.style.display = showRetry ? 'inline-flex' : 'none';
}

function updateProgress(ev) {
    if (ev.id && (ev.task === 'edit' || ev.task === 'delete')) currentMessageOperationId = Number(ev.id);
    else if (ev.id) currentBroadcastId = Number(ev.id);

    const msg = document.getElementById('progress-message');
    const bar = document.getElementById('progress-bar');
    const counter = document.getElementById('progress-counter');

    msg.textContent = ev.message || 'Обработка...';
    counter.textContent = `${ev.current || 0} / ${ev.total || 0}`;
    const percent = ev.total > 0 ? (ev.current / ev.total) * 100 : 0;
    bar.style.width = percent + '%';
    bar.setAttribute('aria-valuenow', String(Math.round(percent)));
    bar.style.background = ev.type === 'error' ? '#e53935' : '#4CAF50';
    renderProgressActions(ev);
    const retryBtn = document.getElementById('progress-retry-btn');
    if (retryBtn) retryBtn.dataset.task = ev.task || '';
    if ((ev.task === 'edit' || ev.task === 'delete') && ev.type !== 'progress') {
        api(`/api/message-operation?id=${encodeURIComponent(ev.id)}`).then(resp => resp.ok ? resp.json() : null)
            .then(data => { if (data && data.success) renderMessageOperationErrors(data.targets || []); }).catch(() => {});
        if (ev.status === 'completed' || ev.status === 'cancelled') forgetMessageOperation(ev.id);
    }
}

function handleProgressEvent(ev) {
    if (ev.type === 'progress') {
        showProgress(); updateProgress(ev);
    } else if (ev.type === 'done') {
        updateProgress(ev); hideProgress();
        if (ev.task === 'send' || ev.task === 'schedule' || ev.task === 'edit' || ev.task === 'delete') loadMessages();
        if (ev.task === 'schedule') loadScheduledList();
    } else if (ev.type === 'error') {
        updateProgress(ev); hideProgress(Number(ev.failed) > 0 ? 30000 : 2000);
        if (ev.task === 'schedule') loadScheduledList();
        if (ev.task === 'edit' || ev.task === 'delete') loadMessages();
    }
}

if (!mustChangePassword) {
    restoreMessageOperations();
    const connectionStatus = document.getElementById('connectionStatus');
    const setConnection = (state, text) => {
        if (connectionStatus) { connectionStatus.dataset.state = state; connectionStatus.textContent = text; }
    };
    let retryDelay = 1000;
    const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
    async function consumeEvents() {
        const response = await api('/api/events', { headers: { Accept: 'text/event-stream' } });
        if (response.status === 429) {
            const data = await response.json().catch(() => ({}));
            setConnection('rate-limited', data.error || 'Лимит подключений: обновите страницу позже');
            return false;
        }
        if (!response.ok || !response.body) throw new Error('Поток событий недоступен');
        setConnection('connected', 'События подключены');
        const connectedAt = Date.now();
        const reader = response.body.getReader();
        const decoder = new TextDecoder();
        let buffer = '';
        while (true) {
            const { value, done } = await reader.read();
            if (done) throw new Error('Поток событий завершился');
            if (Date.now() - connectedAt >= 30000) retryDelay = 1000;
            buffer += decoder.decode(value, { stream: true });
            const frames = buffer.split(/\r?\n\r?\n/);
            buffer = frames.pop() || '';
            for (const frame of frames) {
                const data = frame.split(/\r?\n/).filter(line => line.startsWith('data:')).map(line => line.slice(5).trim()).join('\n');
                if (data) { try { handleProgressEvent(JSON.parse(data)); } catch (_) { } }
            }
        }
    }
    (async function connectEvents() {
        while (true) {
            try {
                const retry = await consumeEvents();
                if (retry === false) return;
            } catch (error) {
                setConnection('reconnecting', 'Нет связи с событиями · повторное подключение…');
                await wait(retryDelay);
                retryDelay = Math.min(retryDelay * 2, 30000);
            }
        }
    })();
}

const progressCancelBtn = document.getElementById('progress-cancel-btn');
const progressRetryBtn = document.getElementById('progress-retry-btn');

if (progressCancelBtn) {
    progressCancelBtn.addEventListener('click', async () => {
        const task = document.getElementById('progress-retry-btn').dataset.task;
        const isMessageOperation = task === 'edit' || task === 'delete';
        if (isMessageOperation ? !currentMessageOperationId : !currentBroadcastId) return;
        progressCancelBtn.disabled = true;
        try {
            const resp = await api(isMessageOperation ? '/api/message-operation/cancel' : '/api/broadcast/cancel', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ id: isMessageOperation ? currentMessageOperationId : currentBroadcastId }),
            });
            const data = await resp.json();
            if (data.success) showStatus(isMessageOperation ? 'Операция отменяется' : 'Рассылка отменяется', 'success', 6000);
            else showStatus('❌ ' + data.error, 'error', 8000);
        } catch (err) { showStatus('❌ Нет соединения с сервером', 'error'); }
        progressCancelBtn.disabled = false;
    });
}

if (progressRetryBtn) {
    progressRetryBtn.addEventListener('click', async () => {
        const task = progressRetryBtn.dataset.task;
        const isMessageOperation = task === 'edit' || task === 'delete';
        if (isMessageOperation ? !currentMessageOperationId : !currentBroadcastId) return;
        progressRetryBtn.disabled = true;
        try {
            const resp = await api(isMessageOperation ? '/api/message-operation/retry' : '/api/broadcast/retry', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ id: isMessageOperation ? currentMessageOperationId : currentBroadcastId }),
            });
            const data = await resp.json();
            if (data.success) {
                showStatus(isMessageOperation ? 'Повтор ошибок запущен' : `✅ Повтор запущен (${data.retried} чатов)`, 'success', 6000);
                progressRetryBtn.style.display = 'none';
            } else {
                showStatus('❌ ' + data.error, 'error', 8000);
            }
        } catch (err) { showStatus('❌ Нет соединения с сервером', 'error'); }
        progressRetryBtn.disabled = false;
    });
}

async function runTask(url, payload) {
    showProgress();
    updateProgress({ current: 0, total: 1, message: 'Подготовка...', type: 'progress' });

    const resp = await api(url, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
    });

    if (!resp.ok) {
        let data = {};
        try { data = await resp.json(); } catch (e) { /* ignore */ }
        return { success: false, error: data.error || `HTTP ${resp.status}` };
    }
    return resp.json();
}

/* ============================================================
   13. ОТЛОЖЕННАЯ ОТПРАВКА И ЗАПЛАНИРОВАННЫЕ
   ============================================================ */
scheduleToggle.addEventListener('change', () => {
    scheduleInput.classList.toggle('hidden', !scheduleToggle.checked);
    if (scheduleToggle.checked) {
        const d = new Date(Date.now() + 10 * 60 * 1000);
        const pad = n => String(n).padStart(2, '0');
        scheduledAt.value = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
    }
});

// datetime-local отдаёт локальное время без пояса. Сервер принимает и его
// (для старого фронтенда), но новый интерфейс отправляет UTC в RFC3339,
// чтобы расписание не зависело от TZ сервера.
function toScheduleUTC(value) {
    if (!value) return '';
    const date = new Date(value);
    return isNaN(date.getTime()) ? value : date.toISOString();
}

async function scheduleMessage(chatId, text, hashes, scheduledAtValue) {
    const delay = getDefaultDelay();
    const data = { chatid: chatId, text, hashes: hashes || [], scheduled_at: toScheduleUTC(scheduledAtValue), delay: delay };

    sendButton.disabled = true; selectAllBtn.disabled = true;
    try {
        const resp = await api('/api/schedule-message', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data) });
        const result = await resp.json();
        if (resp.ok && result.success) {
            clearUploadedFiles();
            const when = result.scheduled_at ? new Date(result.scheduled_at).toLocaleString('ru-RU') : '';
            showStatus(`✅ Запланировано на ${when} (${result.count} чатов)`, 'success', 6000);
            scheduledAt.value = ''; scheduleToggle.checked = false; scheduleInput.classList.add('hidden');
            loadScheduledList();
        } else { showStatus('❌ ' + result.error, 'error', 8000); }
    } catch (err) { showStatus('❌ Нет соединения с сервером', 'error'); }
    sendButton.disabled = false; selectAllBtn.disabled = false;
}

function formatScheduledAt(value) {
    if (!value) return '';
    const date = new Date(value);
    return isNaN(date.getTime()) ? value : date.toLocaleString('ru-RU');
}

async function loadScheduledList() {
    try {
        const resp = await api('/db/get_scheduled');
        const data = await resp.json();
        renderScheduledList(data.scheduled || []);
    } catch (err) { console.error('loadScheduledList:', err); }
}

function renderScheduledList(items) {
    scheduledList.innerHTML = '';
    if (!items || items.length === 0) {
        scheduledList.innerHTML = '<p class="migrated-style-136">Нет запланированных задач</p>';
        return;
    }

    items.forEach(item => {
        let preview = '—'; let count = 0; let fullText = 'Без текста';
        try {
            const p = JSON.parse(item.payload);
            preview = (p.text || '').slice(0, 60) || '(пусто)';
            if (p.text && p.text.length > 60) preview += '…';
            count = (p.chatid || []).length;
            fullText = p.text ? p.text.trim() : 'Без текста';
            if (fullText.length > 200) fullText = fullText.slice(0, 200) + '...';
        } catch (e) { /* ignore */ }

        // ЗАМЕНЯЕМ ЭМОДЗИ НА НАШИ ИКОНКИ
        const statusMap = {
            pending: '<icon name="hourglass"></icon> Ожидает',
            sending: '<icon name="refresh"></icon> Отправляется',
            sent: '<icon name="check"></icon> Отправлено',
            error: '<icon name="x"></icon> Ошибка'
        };

        const div = document.createElement('div');
        div.className = 'scheduled-item';
        div.title = `Текст: ${fullText} | Чатов: ${count}`;

        // ОБОРАЧИВАЕМ СТАТУС В ПЛАШКУ С КЛАССОМ
        div.innerHTML = `
            <div class="migrated-style-137">
                <div class="migrated-style-138">${escapeHtml(formatScheduledAt(item.scheduled_at))}</div>
                <div class="migrated-style-139">${escapeHtml(preview)}</div>
                <div class="schedule-status ${['pending','sending','sent','error'].includes(item.status) ? item.status : 'error'}">
                    ${statusMap[item.status] || escapeHtml(item.status)} • чатов: ${count}
                </div>
            </div>
            ${(item.status === 'pending' || item.status === 'error')
                ? `<button class="btn btn-danger del-sched-btn migrated-style-140" data-id="${escapeHtml(item.id)}" title="Удалить эту задачу из расписания">
                     <icon name="x"></icon>
                   </button>`
                : ''}
        `;
        scheduledList.appendChild(div);
    });

    scheduledList.querySelectorAll('.del-sched-btn').forEach(btn => {
        btn.addEventListener('click', async e => {
            e.stopPropagation();
            const id = Number(btn.dataset.id);
            showConfirm('Удалить запланированную рассылку?', async () => {
                try {
                    const resp = await api('/db/delete_scheduled', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id }) });
                    const data = await resp.json();
                    if (data.success) { showStatus('✅ Рассылка удалена', 'success'); loadScheduledList(); }
                    else { showStatus('❌ ' + data.error, 'error'); }
                } catch (err) { showStatus('❌ Ошибка сети', 'error'); }
            });
        });
    });
}
if (!mustChangePassword) loadScheduledList();

/* ============================================================
   14. ОКНО ПОДТВЕРЖДЕНИЯ
   ============================================================ */
let confirmCallback = null;
function showConfirm(text, callback) {
    confirmMessage.textContent = text;
    confirmCallback = callback;
    openModal(confirmModal);
}
confirmYesBtn.addEventListener('click', () => { closeModal(confirmModal); if (confirmCallback) { confirmCallback(); confirmCallback = null; } });
confirmNoBtn.addEventListener('click', () => { closeModal(confirmModal); confirmCallback = null; });
confirmModal.addEventListener('click', (e) => { if (e.target === confirmModal) { closeModal(confirmModal); confirmCallback = null; } });

/* ============================================================
   15. НАСТРОЙКИ И БЕЗОПАСНОСТЬ
   ============================================================ */
// Открытие окна настроек
function getDefaultDelay() {
    let raw;
    try { raw = localStorage.getItem('defaultDelay'); } catch (_) { raw = null; }
    if (raw === null || !/^(0|[1-9]\d*)$/.test(raw)) return 1000;
    const value = Number.parseInt(raw, 10);
    return Number.isFinite(value) && value >= 0 && value <= 60000 ? value : 1000;
}

// Оценка времени рассылки: получатели / min(общий лимит MAX, частота паузы).
function estimateBroadcastMinutes(recipients) {
    const delay = getDefaultDelay();
    const byPause = delay > 0 ? 1000 / delay : Infinity;
    const rps = Math.min(chatMaxRPS > 0 ? chatMaxRPS : 20, byPause);
    if (!(rps > 0) || !(recipients > 0)) return '';
    const minutes = Math.ceil(recipients / rps / 60);
    return minutes > 0 ? `, ≈ ${minutes} мин` : '';
}

settingsBtn.addEventListener('click', () => {
    let savedDelay = getDefaultDelay();
    settingsDefaultDelay.value = savedDelay;
    openModal(settingsModal);
});

// Закрытие окна настроек
closeSettingsBtn.addEventListener('click', () => { closeModal(settingsModal); });
settingsModal.addEventListener('click', (e) => { if (e.target === settingsModal) closeModal(settingsModal); });


const themeBtnText = document.getElementById('themeBtnText');

function updateThemeButton(theme) {
    if (themeBtnText) {
        // Меняем только текст внутри span, не трогая SVG-иконку
        themeBtnText.textContent = theme === 'dark' ? 'Включить светлую тему' : 'Включить тёмную тему';
    }
}

function loadTheme() {
    const saved = localStorage.getItem('theme') || 'dark';
    document.documentElement.setAttribute('data-theme', saved);
    updateThemeButton(saved);
}

if (settingsThemeToggle) {
    settingsThemeToggle.addEventListener('click', () => {
        const current = document.documentElement.getAttribute('data-theme');
        const next = current === 'dark' ? 'light' : 'dark';

        document.documentElement.setAttribute('data-theme', next);
        localStorage.setItem('theme', next);

        updateThemeButton(next);
    });
}

// Запускаем при старте
loadTheme();

// АВТОСОХРАНЕНИЕ ЗАДЕРЖКИ
function autoSaveDelay() {
    const parsed = /^(0|[1-9]\d*)$/.test(settingsDefaultDelay.value) ? Number.parseInt(settingsDefaultDelay.value, 10) : NaN;
    const val = Number.isFinite(parsed) ? Math.min(60000, Math.max(0, parsed)) : 1000;
    settingsDefaultDelay.value = String(val);
    if (val !== getDefaultDelay()) {
        try { localStorage.setItem('defaultDelay', String(val)); } catch (_) { }
        showStatus(`Задержка сохранена: ${val} мс`, 'success', 2000);
    }
}

// Вызываем сохранение ТОЛЬКО когда пользователь убрал фокус с поля (кликнул мимо)
settingsDefaultDelay.addEventListener('blur', autoSaveDelay);

// Чтобы при нажатии Enter тоже срабатывало сохранение (вызываем потерю фокуса)
settingsDefaultDelay.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
        e.preventDefault();
        settingsDefaultDelay.blur();
    }
});

// Загрузка сохраненных настроек при старте страницы
document.addEventListener('DOMContentLoaded', () => {
    let savedDelay = getDefaultDelay();
    try { localStorage.setItem('defaultDelay', String(savedDelay)); } catch (_) { }
    if (settingsDefaultDelay) settingsDefaultDelay.value = savedDelay;
});

// Переключение табов в настройках
document.querySelectorAll('.settings-tab').forEach(tab => {
    tab.addEventListener('click', () => {
        document.querySelectorAll('.settings-tab').forEach(t => t.classList.remove('active'));
        document.querySelectorAll('.settings-content').forEach(c => c.classList.remove('active'));

        tab.classList.add('active');
        document.querySelectorAll('.settings-tab').forEach(t => {
            t.setAttribute('aria-selected', t === tab ? 'true' : 'false');
        });
        document.getElementById('stab-' + tab.dataset.stab).classList.add('active');
    });
});

// Логика показа/скрытия пароля (Глазик)
document.querySelectorAll('.password-toggle').forEach(btn => {
    btn.addEventListener('click', () => {
        const targetId = btn.getAttribute('data-target');
        const input = document.getElementById(targetId);

        if (input.type === 'password') {
            input.type = 'text';
            btn.textContent = '🙈';
        } else {
            input.type = 'password';
            btn.textContent = '👁️';
        }
    });
});

// Оценка сложности пароля
newPassword.addEventListener('input', () => {
    const val = newPassword.value;
    let score = 0;

    if (val.length >= 8) score++;
    if (val.match(/[a-z]/) && val.match(/[A-Z]/)) score++;
    if (val.match(/\d/)) score++;
    if (val.match(/[^a-zA-Z\d]/)) score++;

    let width = "0%", color = "transparent", text = "Сложность пароля";

    if (val.length === 0) { width = "0%"; color = "transparent"; text = "Сложность пароля"; }
    else if (score <= 1) { width = "33%"; color = "#e53935"; text = "Слабый пароль"; }
    else if (score === 2) { width = "66%"; color = "#f0883e"; text = "Средний пароль"; }
    else if (score >= 3) { width = "100%"; color = "#3fb950"; text = "Надежный пароль"; }

    pwdStrengthBar.style.width = width;
    pwdStrengthBar.style.background = color;
    pwdStrengthText.textContent = text;
    pwdStrengthText.style.color = color === "transparent" ? "var(--text-secondary)" : color;
});

// Отправка формы смены пароля
changePasswordBtn.addEventListener('click', async () => {
    const oldPwd = oldPassword.value;
    const newPwd = newPassword.value;
    const confPwd = confirmPassword.value;

    if (!oldPwd || !newPwd || !confPwd) return showStatus('Заполните все поля', 'error');
    if (newPwd.length < 8) return showStatus('Новый пароль должен быть не менее 8 символов', 'error');
    if (newPwd !== confPwd) return showStatus('Новые пароли не совпадают', 'error');

    changePasswordBtn.disabled = true;
    changePasswordBtn.textContent = 'Смена...';

    try {
        const resp = await api('/api/change-password', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ old_password: oldPwd, new_password: newPwd })
        });

        const data = await resp.json();

        if (data.success) {
            showStatus('✅ Пароль успешно изменен', 'success');
            oldPassword.value = ''; newPassword.value = ''; confirmPassword.value = '';
            pwdStrengthBar.style.width = '0%';
            pwdStrengthText.textContent = 'Сложность пароля';
            pwdStrengthText.style.color = 'var(--text-secondary)';
            if (mustChangePassword) {
                window.location.replace('/');
                return;
            }
            closeModal(settingsModal);
        } else {
            showStatus('❌ ' + data.error, 'error');
        }
    } catch (err) {
        showStatus('❌ Ошибка сети', 'error');
    } finally {
        changePasswordBtn.disabled = false;
        changePasswordBtn.textContent = 'Сменить пароль';
    }
});

/* ============================================================
   16. ИВЕНТЫ
   ============================================================ */
if (mustChangePassword) {
    openModal(settingsModal);
    document.querySelector('.settings-tab[data-stab="security"]')?.click();
} else {
    loadChats(); loadEditSearchChats(); loadMessages();
}

exitbtn.addEventListener('click', logout);
fileInput.addEventListener('change', uploadFile);
editFileInput.addEventListener('change', uploadEditFile);
ImportFileInput.addEventListener('change', importExcelFile);
exportBdBtn.addEventListener('click', exportExcelFile);
const exportMessagesBtn = document.getElementById('exportMessagesBtn');
if (exportMessagesBtn) exportMessagesBtn.addEventListener('click', () => { window.location.href = '/api/export/excel?table=messages'; });

sendButton.addEventListener('click', () => {
    if (sendButton.disabled) return;
    const chatId = get_selected_chatid();
    const message = messageInput.value.trim();
    const types = uploadedFiles.map(file => file.type);

    let image_video_count = 0; let file_audio_count = 0;
    for (const t of types) { if (t === "image" || t === "video") image_video_count++; else file_audio_count++; }

    if (chatId.length === 0) { showStatus('Выберите хотя бы один чат', 'error'); }
    else if (chatId.length > chatMaxRecipients) { showStatus(`Лимит рассылки — ${chatMaxRecipients} чатов за один запуск`, 'error'); }
    else if ((image_video_count + file_audio_count) > 12) { showStatus('Нельзя отослать больше 12 вложений', 'error'); }
    else if ((image_video_count > 0) && (file_audio_count > 0)) { showStatus('Фото/Видео и Аудио/Файл не могут быть в одном сообщении', 'error'); }
    else if (file_audio_count > 1) { showStatus('Больше 1 Файла/Аудио не могут быть в одном сообщении', 'error'); }
    else if (!message) { showStatus('Введите сообщение', 'error'); }
    else if (scheduleToggle.checked && !scheduledAt.value) { showStatus('Укажите дату и время отправки', 'error'); }
    else {
        const action = scheduleToggle.checked ? 'Запланировать' : 'Отправить';
        const preview = message.length > 80 ? message.slice(0, 80) + '…' : message;
        showConfirm(`${action} в ${chatId.length} чатов? «${preview}» Вложений: ${uploadedFiles.length}${estimateBroadcastMinutes(chatId.length)}`, () => {
            if (scheduleToggle.checked) {
                scheduleMessage(chatId, message, get_array_files_hashes(uploadedFiles), scheduledAt.value);
            } else {
                sendMessage(chatId, message, get_array_files_hashes(uploadedFiles));
            }
        });
    }
});

editSendButton.addEventListener('click', () => {
    const message = editText.value.trim();
    const existingFiles = editUploadedFiles.filter(f => f.unic_id);
    const newFiles = editUploadedFiles.filter(f => !f.unic_id);
    const keepAttachmentIDs = get_array_attachment_ids(existingFiles);
    const hashes = newFiles.map(f => f.hash).filter(Boolean);
    const unic_id = unicid.value;

    let image_video_count = 0; let file_audio_count = 0;
    for (const t of get_array_files_type(editUploadedFiles)) { if (t === "image" || t === "video") image_video_count++; else file_audio_count++; }

    if (!message) { showStatus('Введите сообщение', 'error'); }
    else if ((image_video_count + file_audio_count) > 12) { showStatus('Нельзя отослать больше 12 вложений', 'error'); }
    else if ((image_video_count > 0) && (file_audio_count > 0)) { showStatus('Фото/Видео и Аудио/Файл не могут быть в одном сообщении', 'error'); }
    else if (file_audio_count > 1) { showStatus('Больше 1 Файла/Аудио не могут быть в одном сообщении', 'error'); }
    else if (!unic_id) { showStatus('Уникальный ID сообщения не найден', 'error'); }
    else if (newFiles.length > 0 && hashes.length !== newFiles.length) { showStatus('Не все файлы загружены, повторите загрузку', 'error'); }
    else { editMessage(message, Number(unic_id), keepAttachmentIDs, hashes); }
});

editCancleButton.addEventListener('click', clearEditCard);
clearFilesBtn.addEventListener('click', () => { clearUploadedFiles(); showStatus('Файлы очищены', 'info'); });
editClearFilesBtn.addEventListener('click', () => { releaseFilePreviews(editUploadedFiles); editUploadedFiles = []; renderFilesList(editFilesList, editFilesInfo, editUploadedFiles, removeUploadedEditFile); editFileInput.value = ''; showStatus('Файлы очищены', 'info'); });

selectAllBtn.addEventListener('click', () => {
    const checkboxes = document.querySelectorAll('.chat-checkbox');
    const selected = document.querySelectorAll('.chat-checkbox:checked');
    if ([...checkboxes].length > [...selected].length && selectedChatIds.size < chatMaxRecipients) {
        checkboxes.forEach(cb => {
            if (cb.checked) return;
            if (selectedChatIds.size >= chatMaxRecipients) return;
            cb.checked = true; selectedChatIds.add(String(cb.value));
            cb.closest('.chat-item').style.background = 'rgba(88,166,255,0.15)';
        });
    } else {
        checkboxes.forEach(cb => cb.checked = false);
        checkboxes.forEach(cb => selectedChatIds.delete(String(cb.value)));
        document.querySelectorAll('.chat-item').forEach(cb => cb.style.background = '');
    }
    updateSelectedCounter();
    if (chatTotal > chatMaxRecipients || selectedChatIds.size >= chatMaxRecipients) showStatus(`Лимит рассылки: ${chatMaxRecipients} чатов. Сейчас выбрано ${get_selected_chatid().length}.`, 'error', 7000);
});

addChatBtn.addEventListener('click', () => {
    const chatid = document.getElementById('newChatId').value.trim();
    const street = document.getElementById('newChatStreet').value.trim();
    const address = document.getElementById('newChatAddress').value.trim();
    const house = document.getElementById('newChatHouse').value.trim();
    const uk = document.getElementById('newChatUk').value.trim();
    if (!chatid || !street || !address || !house || !uk) showStatus('Заполните все поля для добавления', 'error');
    else add_chat(chatid, street, address, house, uk);
});

editChatCancleButton.addEventListener('click', () => {
    document.querySelectorAll('.edit-item.active').forEach(item => { if (item) item.classList.remove('active') });
    editChatCard.style.display = 'none';
    editChatAddress.value = ''; editChatUk.value = ''; editChatId.value = ''; editChatStreet.value = ''; editChatHouse.value = '';
});

editChatButton.addEventListener('click', () => {
    const chatid = editChatId.value.trim();
    const street = editChatStreet.value.trim();
    const address = editChatAddress.value.trim();
    const house = editChatHouse.value.trim();
    const uk = editChatUk.value.trim();
    if (!chatid || !street || !address || !house || !uk) showStatus('Заполните все поля для редактирования', 'error');
    else edit_chat(chatid, street, address, house, uk);
});

selectErrorBtn.addEventListener('click', () => {
    const checkboxes = document.querySelectorAll('.chat-checkbox');
    const edit_items = document.querySelectorAll('.edit-item');
    const error_chats = [...edit_items].map(item => item.dataset.id);
    checkboxes.forEach(cb => cb.checked = false);
    document.querySelectorAll('.chat-item').forEach(cb => cb.style.background = '');
    checkboxes.forEach(cb => { if (error_chats.find(id => id == cb.value)) { cb.checked = true } });
    document.querySelectorAll('.chat-item').forEach(item => {
        const checkbox = item.querySelector('.chat-checkbox');
        item.style.background = (checkbox && checkbox.checked) ? 'rgba(255,8,8,0.15)' : '';
    });
    updateSelectedCounter();
    showStatus('✅ Перейдите во вкладку отправки', 'success');
});

searchChatBtn.addEventListener('click', loadSearchChats);
editSearchChatBtn.addEventListener('click', loadEditSearchChats);
document.getElementById('refreshScheduledBtn').addEventListener('click', loadScheduledList);
document.getElementById('previewButton').addEventListener('click', () => { showPreview(messageInput, uploadedFiles) });
document.getElementById('editpreviewButton').addEventListener('click', () => { showPreview(editText, editUploadedFiles) });
closePreviewBtn.addEventListener('click', closePreview);
previewModal.addEventListener('click', (e) => { if (e.target === previewModal) closePreview(); });

/* ============================================================
   17. ГОРЯЧИЕ КЛАВИШИ
   ============================================================ */
document.addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
        if (previewModal.classList.contains('show') || confirmModal.classList.contains('show') || settingsModal.classList.contains('show')) return;
        if (editCard.style.display === 'block' && document.activeElement === editText) {
            e.preventDefault(); editSendButton.click();
        } else if (document.activeElement === messageInput) {
            e.preventDefault(); sendButton.click();
        }
    }

    if (e.key === 'Escape') {
        if (previewModal.classList.contains('show')) closePreview();
        if (confirmModal.classList.contains('show')) { closeModal(confirmModal); confirmCallback = null; }
        if (settingsModal.classList.contains('show')) {
            // Принудительно убираем фокус с поля задержки, чтобы сработало сохранение
            if (document.activeElement === settingsDefaultDelay) {
                settingsDefaultDelay.blur();
            }
            closeModal(settingsModal);
        }
    }
});
