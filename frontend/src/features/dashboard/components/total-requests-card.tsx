import { useState } from 'react';
import { Database } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { formatNumber } from '@/utils/format-number';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Skeleton } from '@/components/ui/skeleton';
import { TimePeriodSelector, type TimePeriod } from '@/components/time-period-selector';
import { useDashboardRequestOverview } from '../data/dashboard';

const comparisonLabel = {
  month: 'dashboard.stats.vsLastMonth',
  week: 'dashboard.stats.vsLastWeek',
  day: 'dashboard.stats.vsYesterday',
} as const;

export function TotalRequestsCard() {
  const { t } = useTranslation();
  const [timePeriod, setTimePeriod] = useState<TimePeriod>('month');
  const { data: stats, isLoading, error } = useDashboardRequestOverview(timePeriod);
  const previous = stats?.previousPeriodRequests;
  const growth = stats && previous != null && previous > 0 ? ((stats.totalRequests - previous) / previous) * 100 : null;

  return (
    <Card className='hover-card relative min-w-0 overflow-hidden'>
      <CardHeader className='relative z-10 flex flex-wrap items-center gap-2 pb-2'>
        <div className='flex min-w-0 items-center gap-2'>
          <div className='bg-primary/10 text-primary dark:bg-primary/20 shrink-0 rounded-lg p-1.5'>
            <Database className='h-4 w-4' />
          </div>
          <CardTitle className='text-sm leading-tight font-medium'>{t('dashboard.stats.allTimeRequests')}</CardTitle>
        </div>
        <div className='ml-auto shrink-0 whitespace-nowrap'>
          <TimePeriodSelector value={timePeriod} onChange={setTimePeriod} />
        </div>
      </CardHeader>
      <CardContent className='relative z-10'>
        {isLoading ? (
          <div className='space-y-2'>
            <Skeleton className='h-8 w-[80px]' />
            <Skeleton className='mt-1 h-4 w-[140px]' />
          </div>
        ) : error ? (
          <div className='text-sm text-red-500'>{t('common.loadError')}</div>
        ) : (
          <div className='space-y-2'>
            <div className='font-mono text-3xl font-bold'>{formatNumber(stats?.totalRequests ?? 0)}</div>
            {timePeriod !== 'allTime' && (
              <div
                className={`flex flex-wrap items-center gap-1 text-xs font-medium ${growth == null || growth >= 0 ? 'text-primary' : 'text-red-500'}`}
              >
                {growth != null ? (
                  <span
                    className={`rounded-md px-1.5 py-0.5 ${growth >= 0 ? 'bg-primary/10 border-primary/20 border' : 'border border-red-500/20 bg-red-500/10'}`}
                  >
                    {growth >= 0 ? '+' : ''}
                    {growth.toFixed(0)}%
                  </span>
                ) : (
                  <span className='text-muted-foreground'>{t('dashboard.stats.noPreviousRequests')}</span>
                )}
                {growth != null && <span className='text-muted-foreground'>{t(comparisonLabel[timePeriod])}</span>}
              </div>
            )}
          </div>
        )}
      </CardContent>
      <div aria-hidden='true' className='text-primary/5 pointer-events-none absolute -right-4 -bottom-4 opacity-50'>
        <div className='h-24 w-24'>
          <svg viewBox='0 0 24 24' fill='none' xmlns='http://www.w3.org/2000/svg'>
            <path
              d='M3 13.5C3 13.5 7 19 12 19C17 19 21 13.5 21 13.5'
              stroke='currentColor'
              strokeWidth='2'
              strokeLinecap='round'
              strokeLinejoin='round'
            />
            <path
              d='M3 9C3 9 7 14 12 14C17 14 21 9 21 9'
              stroke='currentColor'
              strokeWidth='2'
              strokeLinecap='round'
              strokeLinejoin='round'
            />
            <path
              d='M3 4.5C3 4.5 7 10 12 10C17 10 21 4.5 21 4.5'
              stroke='currentColor'
              strokeWidth='2'
              strokeLinecap='round'
              strokeLinejoin='round'
            />
          </svg>
        </div>
      </div>
    </Card>
  );
}
