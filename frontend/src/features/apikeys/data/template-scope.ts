import { useCallback } from 'react';
import { usePermissions } from '@/hooks/usePermissions';

export type TemplateScope = 'global' | 'project';

export function useTemplatePermissions() {
  const { user, isOwner, hasSystemScope } = usePermissions();
  const canWriteGlobal = hasSystemScope('write_api_keys');
  const canWriteProject = useCallback(
    (projectID: string | null | undefined) => {
      if (!projectID) return false;
      if (isOwner) return true;
      const project = user?.projects?.find((p) => p.projectID === projectID);
      return project?.isOwner === true;
    },
    [isOwner, user?.projects]
  );
  const canWriteTemplate = (projectID: string | null) =>
    projectID === null ? canWriteGlobal : canWriteProject(projectID);
  return { canWriteGlobal, canWriteProject, canWriteTemplate, canWriteAnyProject: isOwner || !!user?.projects?.some((p) => p.isOwner) };
}
