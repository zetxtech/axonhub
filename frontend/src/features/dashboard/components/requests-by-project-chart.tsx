import { useCallback, useMemo } from 'react';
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

interface RequestsByProjectChartProps {
  timePeriod: TimePeriod;
}

/** Requests and cost per project, from the same aggregate the analytics page uses. */
export function RequestsByProjectChart({ timePeriod }: RequestsByProjectChartProps) {
  const { t, i18n } = useTranslation();
  const filter = useMemo(() => timePeriodToAnalyticsFilter(timePeriod), [timePeriod]);
  const { data: projectStats, isLoading, isFetching, error } = useAnalyticsDimensionStats(filter, 'project');
  const { data: generalSettings, isLoading: isSettingsLoading, isFetching: isSettingsFetching } = useGeneralSettings();

  const isBusy = isLoading || isSettingsLoading;
  const isRefreshing = isFetching || isSettingsFetching;

  const currencyCode = generalSettings?.currencyCode || 'USD';
  const locale = i18n.language.startsWith('zh') ? 'zh-CN' : 'en-US';

  const formatCurrency = useCallback(
    (val: number, fractionDigits: number) =>
      t('currencies.format', {
        val,
        currency: currencyCode,
        locale,
        minimumFractionDigits: fractionDigits,
        maximumFractionDigits: fractionDigits,
      }),
    [currencyCode, locale, t]
  );

  const { chartData, totalRequests, totalCost } = useMemo(() => {
    if (!projectStats) return { chartData: [], totalRequests: 0, totalCost: 0 };

    const data = projectStats
      .map((item) => ({
        name: item.name || item.id,
        requests: item.requestCount,
        cost: item.cost,
      }))
      .sort((a, b) => b.requests - a.requests)
      .slice(0, 10);

    return {
      chartData: data,
      totalRequests: data.reduce((sum, item) => sum + item.requests, 0),
      totalCost: data.reduce((sum, item) => sum + item.cost, 0),
    };
  }, [projectStats]);

  if (isBusy) {
    return (
      <div className='flex h-[300px] items-center justify-center'>
        <Skeleton className='h-[250px] w-[250px] rounded-full' />
      </div>
    );
  }

  const legendItems = chartData.map((item, index) => ({
    name: item.name,
    index: index + 1,
    color: COLORS[index % COLORS.length],
    primaryValue: formatNumber(item.requests),
    secondaryValue: formatCurrency(item.cost, 4),
  }));

  type CombinedTooltipProps = TooltipProps<number, string> & {
    payload?: Array<{
      name?: string;
      value?: number;
      payload?: {
        name: string;
        requests: number;
        cost: number;
      };
    }>;
  };

  const tooltipContent = (props: CombinedTooltipProps) => {
    const payload = props.payload;
    if (!props.active || !payload?.length) return null;

    const data = payload[0].payload;
    if (!data) return null;

    const reqPercent = totalRequests ? (data.requests / totalRequests) * 100 : 0;
    const costPercent = totalCost ? (data.cost / totalCost) * 100 : 0;

    return (
      <div className='bg-background/90 rounded-md border px-3 py-2 text-xs shadow-sm backdrop-blur'>
        <div className='text-foreground text-sm font-medium mb-1'>{data.name}</div>
        <div className='space-y-1'>
          <div className='flex justify-between gap-4'>
            <span className='text-muted-foreground'>{t('dashboard.stats.requests')}:</span>
            <span className='font-medium'>
              {formatNumber(data.requests)} ({reqPercent.toFixed(0)}%)
            </span>
          </div>
          <div className='flex justify-between gap-4'>
            <span className='text-muted-foreground'>{t('dashboard.stats.totalCost')}:</span>
            <span className='font-medium'>
              {formatCurrency(data.cost, 4)} ({costPercent.toFixed(0)}%)
            </span>
          </div>
        </div>
      </div>
    );
  };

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
              <YAxis yAxisId='left' tickLine={false} axisLine={false} width={60} tick={{ fontSize: 12, fill: 'var(--muted-foreground)' }} />
              <YAxis
                yAxisId='right'
                orientation='right'
                tickLine={false}
                axisLine={false}
                width={70}
                tick={{ fontSize: 12, fill: 'var(--muted-foreground)' }}
                tickFormatter={(value) => formatCurrency(value, 0)}
              />
              <Tooltip content={tooltipContent} cursor={{ fill: 'var(--muted)' }} />
              <Bar yAxisId='left' dataKey='requests' radius={[6, 6, 0, 0]} isAnimationActive={false}>
                {chartData.map((_, index) => (
                  <Cell key={`cell-${index}`} fill={COLORS[index % COLORS.length]} />
                ))}
              </Bar>
              <Bar yAxisId='right' dataKey='cost' radius={[6, 6, 0, 0]} fill='var(--chart-5)' opacity={0.5} isAnimationActive={false} />
            </BarChart>
          </ResponsiveContainer>

          <ChartLegend items={legendItems} />
        </>
      )}

      {isRefreshing && (
        <div className='bg-background/50 absolute inset-0 flex items-center justify-center'>
          <Loader2 className='text-muted-foreground h-6 w-6 animate-spin' />
        </div>
      )}
    </div>
  );
}
