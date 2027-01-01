import { NotFound } from '@/components/NotFound';
import { found } from '@/lib/found';
import InstrumentPage from './InstrumentPage';

export default async function Page({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  if (!(await found(`/instruments/${encodeURIComponent(slug)}`))) return <NotFound what="instrument" />;
  return <InstrumentPage />;
}
