import { useCallback, useEffect, useMemo } from 'react';
import { useForm } from 'react-hook-form';
import { zodResolver } from '@hookform/resolvers/zod';
import { format, type Locale } from 'date-fns';
import { zhCN, enUS } from 'date-fns/locale';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Form, FormControl, FormField, FormItem, FormLabel, FormMessage } from '@/components/ui/form';
import { Input } from '@/components/ui/input';
import { Progress } from '@/components/ui/progress';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { useProjectQuota, useUpdateProjectQuota } from '../data/projects';
import {
  emptyProjectQuotaFormValues,
  projectQuotaFormSchemaFactory,
  projectQuotaToFormValues,
  toProjectQuotaInput,
  type Project,
  type ProjectQuota,
  type ProjectQuotaFormValues,
} from '../data/schema';

interface ProjectQuotaDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  project: Project | null;
}

interface QuotaUsageRowProps {
  label: string;
  used: number;
  limit: number | null | undefined;
  formatValue: (value: number) => string;
}

function QuotaUsageRow({ label, used, limit, formatValue }: QuotaUsageRowProps) {
  const hasLimit = limit != null && limit > 0;
  const percent = hasLimit ? Math.min(100, Math.max(0, (used / limit) * 100)) : 0;

  return (
    <div className='space-y-1'>
      <div className='flex items-center justify-between gap-2 text-xs'>
        <span className='text-muted-foreground'>{label}</span>
        <span className='font-medium'>
          {formatValue(used)}
          {hasLimit ? ` / ${formatValue(limit)}` : ''}
        </span>
      </div>
      {hasLimit && <Progress value={percent} className='h-1.5' />}
    </div>
  );
}

export function ProjectQuotaDialog({ open, onOpenChange, project }: ProjectQuotaDialogProps) {
  const { t, i18n } = useTranslation();
  const locale: Locale = i18n.language.startsWith('zh') ? zhCN : enUS;
  const updateQuota = useUpdateProjectQuota();
  const { data: quotaUsage } = useProjectQuota(project?.id, { enabled: open && !!project?.quota });

  const schema = useMemo(() => projectQuotaFormSchemaFactory(t), [t]);
  const form = useForm<ProjectQuotaFormValues>({
    resolver: zodResolver(schema),
    defaultValues: emptyProjectQuotaFormValues,
  });

  const projectID = project?.id;
  const projectQuota = project?.quota;

  useEffect(() => {
    if (!open) return;
    form.reset(projectQuotaToFormValues(projectQuota));
  }, [open, projectID, projectQuota, form]);

  const enabled = form.watch('enabled');
  const periodType = form.watch('periodType');

  const formatCount = (value: number) => value.toLocaleString(undefined, { maximumFractionDigits: 0 });
  const formatCost = (value: number) => value.toLocaleString(undefined, { maximumFractionDigits: 6 });

  const periodLabel = (quota: ProjectQuota) => {
    const period = quota.period;
    if (period.type === 'past_duration' && period.pastDuration) {
      return `${t('projects.quota.periodPastDuration')} ${period.pastDuration.value} ${t(`projects.quota.unit.${period.pastDuration.unit}`)}`;
    }
    if (period.type === 'calendar_duration' && period.calendarDuration) {
      return `${t('projects.quota.periodCalendarDuration')} ${t(`projects.quota.unit.${period.calendarDuration.unit}`)}`;
    }
    return t('projects.quota.periodAllTime');
  };

  const onSubmit = useCallback(
    async (values: ProjectQuotaFormValues) => {
      if (!project) return;

      try {
        await updateQuota.mutateAsync({ id: project.id, quota: toProjectQuotaInput(values) });
        onOpenChange(false);
      } catch {
        // The mutation hook reports the error.
      }
    },
    [project, updateQuota, onOpenChange]
  );

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='max-h-[90vh] overflow-y-auto sm:max-w-2xl'>
        <DialogHeader className='text-left'>
          <DialogTitle>{t('projects.quota.title')}</DialogTitle>
          <DialogDescription>{t('projects.quota.description')}</DialogDescription>
        </DialogHeader>

        <Form {...form}>
          <form id='project-quota-form' onSubmit={form.handleSubmit(onSubmit)} className='space-y-6'>
            <FormField
              control={form.control}
              name='enabled'
              render={({ field }) => (
                <FormItem className='flex items-center justify-between space-y-0 gap-3 rounded-md border p-3'>
                  <div>
                    <FormLabel className='text-sm font-medium'>{t('projects.quota.enabled')}</FormLabel>
                    <p className='text-muted-foreground mt-1 text-xs'>{t('projects.quota.enabledDescription')}</p>
                  </div>
                  <FormControl>
                    <Switch checked={field.value} onCheckedChange={field.onChange} />
                  </FormControl>
                </FormItem>
              )}
            />

            {enabled && (
              <>
                <div className='grid gap-4 md:grid-cols-3'>
                  <FormField
                    control={form.control}
                    name='requests'
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t('projects.quota.requests')}</FormLabel>
                        <FormControl>
                          <Input
                            type='number'
                            min={1}
                            value={field.value ?? ''}
                            onChange={(e) => field.onChange(e.target.value === '' ? null : Number(e.target.value))}
                            placeholder={t('projects.quota.requestsPlaceholder')}
                          />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />
                  <FormField
                    control={form.control}
                    name='totalTokens'
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t('projects.quota.totalTokens')}</FormLabel>
                        <FormControl>
                          <Input
                            type='number'
                            min={1}
                            value={field.value ?? ''}
                            onChange={(e) => field.onChange(e.target.value === '' ? null : Number(e.target.value))}
                            placeholder={t('projects.quota.totalTokensPlaceholder')}
                          />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />
                  <FormField
                    control={form.control}
                    name='cost'
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t('projects.quota.cost')}</FormLabel>
                        <FormControl>
                          <Input
                            inputMode='decimal'
                            value={field.value ?? ''}
                            onChange={(e) => field.onChange(e.target.value === '' ? null : Number(e.target.value))}
                            placeholder={t('projects.quota.costPlaceholder')}
                          />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />
                </div>

                <div className='grid gap-4 md:grid-cols-3'>
                  <FormField
                    control={form.control}
                    name='periodType'
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t('projects.quota.period')}</FormLabel>
                        <FormControl>
                          <Select value={field.value} onValueChange={field.onChange}>
                            <SelectTrigger>
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value='all_time'>{t('projects.quota.periodAllTime')}</SelectItem>
                              <SelectItem value='past_duration'>{t('projects.quota.periodPastDuration')}</SelectItem>
                              <SelectItem value='calendar_duration'>{t('projects.quota.periodCalendarDuration')}</SelectItem>
                            </SelectContent>
                          </Select>
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />

                  {periodType === 'past_duration' && (
                    <>
                      <FormField
                        control={form.control}
                        name='pastDurationValue'
                        render={({ field }) => (
                          <FormItem>
                            <FormLabel>{t('projects.quota.pastDurationValue')}</FormLabel>
                            <FormControl>
                              <Input
                                type='number'
                                min={1}
                                value={field.value ?? ''}
                                onChange={(e) => field.onChange(e.target.value === '' ? null : Number(e.target.value))}
                                placeholder={t('projects.quota.pastDurationValuePlaceholder')}
                              />
                            </FormControl>
                            <FormMessage />
                          </FormItem>
                        )}
                      />
                      <FormField
                        control={form.control}
                        name='pastDurationUnit'
                        render={({ field }) => (
                          <FormItem>
                            <FormLabel>{t('projects.quota.unitLabel')}</FormLabel>
                            <FormControl>
                              <Select value={field.value} onValueChange={field.onChange}>
                                <SelectTrigger>
                                  <SelectValue />
                                </SelectTrigger>
                                <SelectContent>
                                  <SelectItem value='minute'>{t('projects.quota.unit.minute')}</SelectItem>
                                  <SelectItem value='hour'>{t('projects.quota.unit.hour')}</SelectItem>
                                  <SelectItem value='day'>{t('projects.quota.unit.day')}</SelectItem>
                                </SelectContent>
                              </Select>
                            </FormControl>
                            <FormMessage />
                          </FormItem>
                        )}
                      />
                    </>
                  )}

                  {periodType === 'calendar_duration' && (
                    <FormField
                      control={form.control}
                      name='calendarDurationUnit'
                      render={({ field }) => (
                        <FormItem>
                          <FormLabel>{t('projects.quota.unitLabel')}</FormLabel>
                          <FormControl>
                            <Select value={field.value} onValueChange={field.onChange}>
                              <SelectTrigger>
                                <SelectValue />
                              </SelectTrigger>
                              <SelectContent>
                                <SelectItem value='day'>{t('projects.quota.unit.day')}</SelectItem>
                                <SelectItem value='month'>{t('projects.quota.unit.month')}</SelectItem>
                              </SelectContent>
                            </Select>
                          </FormControl>
                          <FormMessage />
                        </FormItem>
                      )}
                    />
                  )}
                </div>
              </>
            )}

            {quotaUsage && (
              <div className='space-y-3 rounded-md border p-3'>
                <div className='flex items-center justify-between gap-2'>
                  <div className='text-sm font-medium'>{t('projects.quota.usageTitle')}</div>
                  <div className='text-muted-foreground text-xs'>{periodLabel(quotaUsage.quota)}</div>
                </div>
                <div className='space-y-2'>
                  <QuotaUsageRow
                    label={t('projects.quota.requests')}
                    used={quotaUsage.usage.requestCount}
                    limit={quotaUsage.quota.requests}
                    formatValue={formatCount}
                  />
                  <QuotaUsageRow
                    label={t('projects.quota.totalTokens')}
                    used={quotaUsage.usage.totalTokens}
                    limit={quotaUsage.quota.totalTokens}
                    formatValue={formatCount}
                  />
                  <QuotaUsageRow
                    label={t('projects.quota.cost')}
                    used={quotaUsage.usage.totalCost}
                    limit={quotaUsage.quota.cost}
                    formatValue={formatCost}
                  />
                </div>
                <div className='text-muted-foreground grid gap-1 text-xs md:grid-cols-2'>
                  <div>
                    {t('projects.quota.windowStart')} {quotaUsage.window.start ? format(quotaUsage.window.start, 'PPpp', { locale }) : '-'}
                  </div>
                  <div>
                    {t('projects.quota.windowEnd')} {quotaUsage.window.end ? format(quotaUsage.window.end, 'PPpp', { locale }) : '-'}
                  </div>
                </div>
              </div>
            )}
          </form>
        </Form>

        <DialogFooter>
          <Button type='button' variant='outline' onClick={() => onOpenChange(false)} disabled={updateQuota.isPending}>
            {t('common.buttons.cancel')}
          </Button>
          <Button type='submit' form='project-quota-form' disabled={updateQuota.isPending}>
            {updateQuota.isPending ? t('common.buttons.saving') : t('common.buttons.save')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
