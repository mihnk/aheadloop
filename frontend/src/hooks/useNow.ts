import { useState } from 'react';
import { useServices } from '@/app/services';

/** The service clock's "now", fixed for the lifetime of the component. */
export function useNow(): Date {
  const clock = useServices().clock;
  const [now] = useState(() => clock.now());
  return now;
}
