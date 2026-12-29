import { useState } from 'react';
import { ShieldCheck } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { formatNumber } from '@/utils/format-number';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Progress } from '@/components/ui/progress';
import { Skeleton } from '@/components/ui/skeleton';
import { TimePeriodSelector, type TimePeriod } from '@/components/time-period-selector';
import { useDashboardRequestOverview } from '../data/dashboard';

export function SuccessRateCard() {
  const { t } = useTranslation();
  const [timePeriod, setTimePeriod] = useState<TimePeriod>('month');
  const { data: stats, isLoading, error } = useDashboardRequestOverview(timePeriod);

  const completed = stats?.completedRequests ?? 0;
  const failed = stats?.failedRequests ?? 0;
  const finished = completed + failed;
  const successRate = finished > 0 ? (completed / finished) * 100 : 0;

  return (
    <Card className='hover-card min-w-0'>
      <CardHeader className='flex flex-wrap items-center gap-2 pb-2'>
        <div className='flex min-w-0 items-center gap-2'>
          <div className='bg-primary/10 text-primary dark:bg-primary/20 shrink-0 rounded-lg p-1.5'>
            <ShieldCheck className='h-4 w-4' />
          </div>
          <CardTitle className='text-sm leading-tight font-medium'>{t('dashboard.cards.successRate')}</CardTitle>
        </div>
        <div className='ml-auto shrink-0 whitespace-nowrap'>
          <TimePeriodSelector value={timePeriod} onChange={setTimePeriod} />
        </div>
      </CardHeader>
      <CardContent>
        {isLoading ? (
          <div className='space-y-2'>
            <Skeleton className='h-8 w-[80px]' />
            <Skeleton className='mt-1 h-4 w-[140px]' />
            <Skeleton className='mt-2 h-2 w-full' />
          </div>
        ) : error ? (
          <div className='text-sm text-red-500'>{t('common.loadError')}</div>
        ) : (
          <div className='space-y-3'>
            <div className='flex items-end justify-between'>
              <div className='font-mono text-3xl font-bold'>
                {successRate.toFixed(1)}
                <span className='text-muted-foreground text-lg'>%</span>
              </div>
            </div>
            <Progress value={successRate} className='h-2' />
            <div className='flex flex-wrap justify-between gap-2 text-xs'>
              <span className='text-muted-foreground'>
                {formatNumber(failed)} {t('dashboard.stats.failedRequests')}
              </span>
              <span className='text-primary font-medium'>
                {formatNumber(completed)} {t('dashboard.stats.completedRequests')}
              </span>
            </div>
          </div>
        )}
      </CardContent>
    </Card>
  );
}
