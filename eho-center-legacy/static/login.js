const form = document.getElementById('loginForm');
const errEl = document.getElementById('err');
const btn = document.getElementById('submitBtn');
const csrfToken = fetch('/api/csrf', { credentials: 'same-origin' }).then(response => response.json()).then(data => data.csrf_token);

form.addEventListener('submit', async event => {
    event.preventDefault();
    errEl.textContent = '';
    btn.disabled = true;
    try {
        const token = await csrfToken;
        const response = await fetch('/api/login', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': token },
            credentials: 'same-origin',
            body: JSON.stringify({ username: form.username.value, password: form.password.value })
        });
        const data = await response.json().catch(() => ({}));
        if (!response.ok) {
            errEl.textContent = data.error || 'Ошибка входа';
            return;
        }
        window.location.href = data.must_change_password ? '/?must_change_password=1' : '/';
    } catch {
        errEl.textContent = 'Сетевая ошибка. Повторите попытку.';
    } finally {
        btn.disabled = false;
    }
});
