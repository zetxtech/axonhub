import { useTranslation } from 'react-i18next';
import { Badge } from '@/components/ui/badge';
import { formatCurrencySimple } from '@/features/analytics/utils/format-currency';
import { useGeneralSettings } from '@/features/system/data/system';
import type { ProjectQuota } from '../data/schema';

interface ProjectQuotaCellProps {
  quota: ProjectQuota | null | undefined;
}

export function ProjectQuotaCell({ quota }: ProjectQuotaCellProps) {
  const { t } = useTranslation();
  const { data: generalSettings } = useGeneralSettings();

  if (!quota) {
    return <span className='text-muted-foreground'>-</span>;
  }

  const currencyCode = generalSettings?.currencyCode || 'USD';
  const parts: string[] = [];

  if (quota.requests != null) {
    parts.push(t('projects.quota.summaryRequests', { value: quota.requests.toLocaleString() }));
  }
  if (quota.totalTokens != null) {
    parts.push(t('projects.quota.summaryTotalTokens', { value: quota.totalTokens.toLocaleString() }));
  }
  if (quota.cost != null) {
    parts.push(formatCurrencySimple(quota.cost, currencyCode));
  }

  const summary = parts.join(' · ');

  return (
    <Badge variant='outline' className='max-w-[240px] truncate font-normal' title={summary}>
      {summary}
    </Badge>
  );
}
