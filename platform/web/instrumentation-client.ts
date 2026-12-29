import { pageChange } from '@/lib/page-change';

// Next calls this at the start of each page change, before the new page has loaded.
export const onRouterTransitionStart = (href: string) => { pageChange.href = href; };
