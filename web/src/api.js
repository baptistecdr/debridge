// The sign-in itself is handled by Cloudflare Access in front of this app.
// If the Access session expires, API calls get redirected to Cloudflare's
// login page, which fails here as a network error or a non-JSON answer.

export class SessionError extends Error {
  constructor() {
    super('Your session has expired. Reload the page to sign in again.');
  }
}

async function request(method, path, body) {
  const headers = { 'X-Requested-With': 'debridge' };
  if (body && !(body instanceof FormData)) headers['Content-Type'] = 'application/json';
  let res;
  try {
    res = await fetch(`/api${path}`, {
      method,
      headers,
      body: body instanceof FormData ? body : body ? JSON.stringify(body) : undefined,
      credentials: 'same-origin',
    });
  } catch {
    throw new SessionError();
  }
  if (res.status === 204) return null;
  const isJSON = (res.headers.get('content-type') || '').includes('application/json');
  if (!isJSON) throw new SessionError();
  const data = await res.json();
  if (!res.ok) throw new Error(data.error || res.statusText);
  return data;
}

export const me = () => request('GET', '/me');
export const status = () => request('GET', '/status');
export const listItems = () => request('GET', '/items');
export const retryItem = (id) => request('POST', `/items/${id}/retry`);
export const resendItem = (id) => request('POST', `/items/${id}/resend`);
export const retryFailed = () => request('POST', '/items/retry-failed');
export const deleteItem = (id) => request('DELETE', `/items/${id}`);

export function addItems(links, files) {
  const form = new FormData();
  form.append('links', links);
  for (const f of files) form.append('files', f, f.name);
  return request('POST', '/items', form);
}
