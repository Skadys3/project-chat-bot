(() => {
    const nativeFetch = window.fetch.bind(window);
    let csrfToken = null;
    let csrfRequest = null;

    async function getCsrfToken(force = false) {
        if (force) { csrfToken = null; csrfRequest = null; }
        if (csrfToken) return csrfToken;
        if (!csrfRequest) {
            csrfRequest = nativeFetch('/api/csrf', { credentials: 'same-origin' })
                .then(async response => {
                    if (!response.ok) throw new Error('Не удалось получить токен безопасности');
                    const data = await response.json();
                    if (!data.csrf_token) throw new Error('Сервер не вернул токен безопасности');
                    csrfToken = data.csrf_token;
                    return csrfToken;
                }).finally(() => { csrfRequest = null; });
        }
        return csrfRequest;
    }

    function errorMessage(status, data) {
        if (data && typeof data.error === 'string' && data.error) return data.error;
        if (status === 413) return 'Файл или запрос слишком большой.';
        if (status === 429) return 'Слишком много запросов. Подождите и повторите попытку.';
        if (status >= 500) return 'Сервис временно недоступен. Попробуйте позже.';
        return `Ошибка запроса (${status}).`;
    }

    async function api(input, init = {}) {
        const method = String(init.method || (input instanceof Request ? input.method : 'GET')).toUpperCase();
        const unsafe = !['GET', 'HEAD', 'OPTIONS'].includes(method);
        const headers = new Headers(init.headers || (input instanceof Request ? input.headers : undefined));
        let requestInit = { ...init, headers, credentials: init.credentials || 'same-origin' };
        if (unsafe) headers.set('X-CSRF-Token', await getCsrfToken());

        for (let attempt = 0; attempt < 2; attempt++) {
            let response;
            try {
                response = await nativeFetch(input, requestInit);
            } catch (error) {
                throw new Error('Сеть недоступна. Проверьте подключение и повторите попытку.');
            }

            if (response.status === 401 && init.redirectOnUnauthorized !== false) {
                window.location.assign('/login');
                return response;
            }
            if (unsafe && response.status === 403 && attempt === 0) {
                const body = await response.clone().json().catch(() => ({}));
                if (body.code === 'csrf_invalid') {
                    headers.set('X-CSRF-Token', await getCsrfToken(true));
                    requestInit = { ...requestInit, headers };
                    continue;
                }
            }
            if (!response.ok) {
                const data = await response.clone().json().catch(() => ({}));
                const body = { ...data, error: errorMessage(response.status, data) };
                return new Response(JSON.stringify(body), {
                    status: response.status, statusText: response.statusText,
                    headers: { 'Content-Type': 'application/json' }
                });
            }
            return response;
        }
        throw new Error('Не удалось выполнить запрос.');
    }

    window.api = api;
    window.getCsrfToken = getCsrfToken;
})();
