// the address of the newest page change; instrumentation-client.ts sets it
export const pageChange = { href: '' };

// tells whether a change to another page still loads; a write of the address would cancel it
export const leaving = () => pageChange.href !== '' && new URL(pageChange.href, location.href).pathname !== location.pathname;
