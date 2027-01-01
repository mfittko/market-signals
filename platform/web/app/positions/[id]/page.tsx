import { NotFound } from '@/components/NotFound';
import { found } from '@/lib/found';
import PositionPage from './PositionPage';

export default async function Page({ params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  if (!(await found(`/positions/${encodeURIComponent(id)}`))) return <NotFound what="position" />;
  return <PositionPage id={id} />;
}
