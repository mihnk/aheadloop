import { Link } from 'react-router';
import { EmptyState } from '@/components/data/States';
import { PageHeader } from '@/components/layout/PageHeader';

export function NotFoundPage() {
  return (
    <>
      <PageHeader title="Not found" />
      <EmptyState title="This page doesn’t exist" action={<Link to="/" className="underline underline-offset-4">Go to Overview</Link>} />
    </>
  );
}
