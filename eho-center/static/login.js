const form = document.getElementById('loginForm');
const errEl = document.getElementById('err');
const btn = document.getElementById('submitBtn');

form.addEventListener('submit', async event => {
    event.preventDefault();
    errEl.textContent = '';
    btn.disabled = true;
    try {
        const response = await api('/api/login', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            credentials: 'same-origin',
            redirectOnUnauthorized: false,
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
