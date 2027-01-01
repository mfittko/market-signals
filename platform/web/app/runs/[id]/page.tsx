import { NotFound } from '@/components/NotFound';
import { found } from '@/lib/found';
import RunPage from './RunPage';

export default async function Page({ params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  if (!(await found(`/runs/${encodeURIComponent(id)}`))) return <NotFound what="run" />;
  return <RunPage />;
}
