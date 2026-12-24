import { useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import { Bar, BarChart, CartesianGrid, Cell, ResponsiveContainer, Tooltip, XAxis, YAxis, type TooltipProps } from 'recharts';
import { Loader2 } from 'lucide-react';
import { formatNumber } from '@/utils/format-number';
import { Skeleton } from '@/components/ui/skeleton';
import { useAnalyticsDimensionStats } from '@/features/analytics/data/analytics';
import { useGeneralSettings } from '../../system/data/system';
import { timePeriodToAnalyticsFilter } from '../utils/time-period-filter';
import type { TimePeriod } from '@/components/time-period-selector';
import { ChartLegend } from './chart-legend';

const COLORS = ['var(--chart-1)', 'var(--chart-2)', 'var(--chart-3)', 'var(--chart-4)', 'var(--chart-5)', 'var(--chart-6)'];

interface TokensByProjectChartProps {
  timePeriod: TimePeriod;
}

/** Token usage per project, from the same aggregate the analytics page uses. */
export function TokensByProjectChart({ timePeriod }: TokensByProjectChartProps) {
  const { t, i18n } = useTranslation();
  const filter = useMemo(() => timePeriodToAnalyticsFilter(timePeriod), [timePeriod]);
  const { data: projectStats, isLoading, isFetching, error } = useAnalyticsDimensionStats(filter, 'project');
  const { data: generalSettings } = useGeneralSettings();

  const currencyCode = generalSettings?.currencyCode || 'USD';
  const locale = i18n.language.startsWith('zh') ? 'zh-CN' : 'en-US';

  const formatCurrency = (val: number) =>
    t('currencies.format', {
      val,
      currency: currencyCode,
      locale,
      minimumFractionDigits: 2,
      maximumFractionDigits: 2,
    });

  const { chartData, totalTokens, totalCost } = useMemo(() => {
    if (!projectStats) return { chartData: [], totalTokens: 0, totalCost: 0 };

    const data = projectStats
      .map((item) => ({
        name: item.name || item.id,
        requestCount: item.requestCount,
        totalTokens: item.totalTokens,
        cost: item.cost,
      }))
      .sort((a, b) => b.totalTokens - a.totalTokens)
      .slice(0, 10);

    return {
      chartData: data,
      totalTokens: data.reduce((sum, item) => sum + item.totalTokens, 0),
      totalCost: data.reduce((sum, item) => sum + item.cost, 0),
    };
  }, [projectStats]);

  if (isLoading) {
    return (
      <div className='flex h-[300px] items-center justify-center'>
        <Skeleton className='h-[250px] w-full rounded-md' />
      </div>
    );
  }

  type Payload = {
    name?: string;
    value?: number;
    payload?: {
      name: string;
      requestCount: number;
      totalTokens: number;
      cost: number;
    };
  };

  type CombinedTooltipProps = TooltipProps<number, string> & {
    payload?: Payload[];
  };

  const tooltipContent = (props: CombinedTooltipProps) => {
    if (!props.active || !props.payload?.length) return null;
    const data = props.payload[0].payload;
    if (!data) return null;

    return (
      <div className='bg-background/90 rounded-md border px-3 py-2 text-xs shadow-sm backdrop-blur'>
        <div className='text-foreground text-sm font-medium mb-1'>{data.name}</div>
        <div className='space-y-1'>
          <div className='flex justify-between gap-4'>
            <span className='text-muted-foreground'>{t('dashboard.stats.totalTokens')}:</span>
            <span className='font-medium'>
              {formatNumber(data.totalTokens)} ({totalTokens ? ((data.totalTokens / totalTokens) * 100).toFixed(0) : 0}%)
            </span>
          </div>
          <div className='flex justify-between gap-4'>
            <span className='text-muted-foreground'>{t('dashboard.stats.requests')}:</span>
            <span className='font-medium'>{formatNumber(data.requestCount)}</span>
          </div>
          <div className='flex justify-between gap-4'>
            <span className='text-muted-foreground'>{t('dashboard.stats.totalCost')}:</span>
            <span className='font-medium'>
              {formatCurrency(data.cost)} ({totalCost ? ((data.cost / totalCost) * 100).toFixed(0) : 0}%)
            </span>
          </div>
        </div>
      </div>
    );
  };

  const legendItems = chartData.map((item, index) => ({
    name: item.name,
    index: index + 1,
    color: COLORS[index % COLORS.length],
    primaryValue: formatNumber(item.totalTokens),
    secondaryValue: formatCurrency(item.cost),
  }));

  return (
    <div className='relative space-y-6'>
      {error ? (
        <div className='flex h-[300px] items-center justify-center'>
          <div className='text-sm text-red-500'>
            {t('dashboard.charts.errorLoadingChart')} {error.message}
          </div>
        </div>
      ) : chartData.length === 0 ? (
        <div className='flex h-[300px] items-center justify-center'>
          <div className='text-muted-foreground text-sm'>{t('dashboard.charts.noProjectData')}</div>
        </div>
      ) : (
        <>
          <ResponsiveContainer width='100%' height={320}>
            <BarChart data={chartData} barSize={32}>
              <CartesianGrid strokeDasharray='3 3' stroke='var(--border)' vertical={false} />
              <XAxis dataKey='name' hide />
              <YAxis
                yAxisId='left'
                tickLine={false}
                axisLine={false}
                width={60}
                tick={{ fontSize: 12, fill: 'var(--muted-foreground)' }}
                tickFormatter={(value) => {
                  if (value === 0) return '0';
                  const mValue = value / 1_000_000;
                  const formatted = mValue.toFixed(3).replace(/\.0+$|(?<=\.\d*[1-9])0+$/g, '');
                  return `${formatted}M`;
                }}
              />
              <Tooltip content={tooltipContent} cursor={{ fill: 'var(--muted)' }} />
              <Bar yAxisId='left' dataKey='totalTokens' radius={[6, 6, 0, 0]} isAnimationActive={false}>
                {chartData.map((_, index) => (
                  <Cell key={`cell-${index}`} fill={COLORS[index % COLORS.length]} />
                ))}
              </Bar>
            </BarChart>
          </ResponsiveContainer>
          <ChartLegend items={legendItems} />
        </>
      )}
      {isFetching && (
        <div className='bg-background/50 absolute inset-0 flex items-center justify-center'>
          <Loader2 className='text-muted-foreground h-6 w-6 animate-spin' />
        </div>
      )}
    </div>
  );
}
