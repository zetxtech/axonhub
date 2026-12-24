import type { TimePeriod } from '@/components/time-period-selector';
import type { AnalyticsFilter } from '@/features/analytics/data/analytics';

/**
 * The dashboard periods are resolved by the server for the dashboard queries, but
 * the analytics dimension query takes explicit instants, so translate here.
 * "allTime" leaves the bounds unset.
 */
export function timePeriodToAnalyticsFilter(period: TimePeriod): AnalyticsFilter {
  if (period === 'allTime') {
    return {};
  }

  const end = new Date();
  const start = new Date(end);

  switch (period) {
    case 'day':
      start.setHours(0, 0, 0, 0);
      break;
    case 'week':
      start.setDate(start.getDate() - 7);
      break;
    case 'month':
      start.setDate(start.getDate() - 30);
      break;
  }

  return { startTime: start.toISOString(), endTime: end.toISOString() };
}
