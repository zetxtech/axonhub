import { useId } from 'react';
import { useTranslation } from 'react-i18next';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import type { TemplateScope } from '../data/template-scope';

export function TemplateScopeSelect({
  scope, onChange, canWriteGlobal, canWriteProject, disabled = false,
}: {
  scope: TemplateScope;
  onChange: (scope: TemplateScope) => void;
  canWriteGlobal: boolean;
  canWriteProject: boolean;
  disabled?: boolean;
}) {
  const { t } = useTranslation();
  const scopeId = useId();
  return (
    <div className='space-y-2'>
      <Label htmlFor={scopeId}>{t('apikeys.profileTemplates.scopeLabel')}</Label>
      <Select value={scope} onValueChange={(value) => onChange(value as TemplateScope)} disabled={disabled}>
        <SelectTrigger id={scopeId} className='w-full sm:w-64'>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectItem value='global' disabled={!canWriteGlobal}>{t('apikeys.profileTemplates.scopeGlobalView')}</SelectItem>
          <SelectItem value='project' disabled={!canWriteProject}>{t('apikeys.profileTemplates.scopeProject')}</SelectItem>
        </SelectContent>
      </Select>
      <p className='text-muted-foreground text-xs'>
        {t(scope === 'global' ? 'apikeys.profileTemplates.scopeGlobalDescription' : 'apikeys.profileTemplates.scopeProjectDescription')}
      </p>
    </div>
  );
}
