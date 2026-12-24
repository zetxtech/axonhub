import { z } from 'zod';
import { pageInfoSchema } from '@/gql/pagination';

export const channelTagsMatchModeSchema = z.enum(['any', 'all', 'none']);
export type ChannelTagsMatchMode = z.infer<typeof channelTagsMatchModeSchema>;

// Project Profile schema
export const projectProfileSchema = z.object({
  name: z.string(),
  channelIDs: z.array(z.number()).optional().nullable(),
  channelTags: z.array(z.string()).optional().nullable(),
  channelTagsMatchMode: channelTagsMatchModeSchema.optional().nullable(),
});
export type ProjectProfile = z.infer<typeof projectProfileSchema>;

// Project Profiles schema
export const projectProfilesSchema = z.object({
  activeProfile: z.string(),
  profiles: z.array(projectProfileSchema).nullable(),
});
export type ProjectProfiles = z.infer<typeof projectProfilesSchema>;

// Project quota schema - same shape as the API key profile quota
export const projectQuotaPeriodSchema = z.object({
  type: z.enum(['all_time', 'past_duration', 'calendar_duration']),
  pastDuration: z
    .object({
      value: z.number(),
      unit: z.enum(['minute', 'hour', 'day']),
    })
    .optional()
    .nullable(),
  calendarDuration: z
    .object({
      unit: z.enum(['day', 'month']),
    })
    .optional()
    .nullable(),
});
export type ProjectQuotaPeriod = z.infer<typeof projectQuotaPeriodSchema>;

export const projectQuotaSchema = z.object({
  requests: z.number().optional().nullable(),
  totalTokens: z.number().optional().nullable(),
  cost: z.number().optional().nullable(),
  period: projectQuotaPeriodSchema,
});
export type ProjectQuota = z.infer<typeof projectQuotaSchema>;

export const projectQuotaUsageSchema = z.object({
  quota: projectQuotaSchema,
  window: z.object({
    start: z.coerce.date().optional().nullable(),
    end: z.coerce.date().optional().nullable(),
  }),
  usage: z.object({
    requestCount: z.number(),
    totalTokens: z.number(),
    totalCost: z.coerce.number(),
  }),
});
export type ProjectQuotaUsage = z.infer<typeof projectQuotaUsageSchema>;

// Project schema based on GraphQL schema
export const projectSchema = z.object({
  id: z.string(),
  createdAt: z.coerce.date(),
  updatedAt: z.coerce.date(),
  name: z.string(),
  description: z.string(),
  status: z.enum(['active', 'archived']),
  profiles: projectProfilesSchema.optional().nullable(),
  quota: projectQuotaSchema.optional().nullable(),
});
export type Project = z.infer<typeof projectSchema>;

// Project Connection schema for GraphQL pagination
export const projectEdgeSchema = z.object({
  node: projectSchema,
  cursor: z.string(),
});

export const projectConnectionSchema = z.object({
  edges: z.array(projectEdgeSchema),
  pageInfo: pageInfoSchema,
  totalCount: z.number(),
});
export type ProjectConnection = z.infer<typeof projectConnectionSchema>;

// Create Project Input - factory function for i18n support
export const createProjectInputSchemaFactory = (t: (key: string) => string) =>
  z.object({
    name: z.string().min(1, t('projects.validation.nameRequired')),
    description: z.string().optional(),
  });

// Default schema for backward compatibility
export const createProjectInputSchema = z.object({
  name: z.string().min(1, 'Project name is required'),
  description: z.string().optional(),
});
export type CreateProjectInput = z.infer<typeof createProjectInputSchema>;

// Update Project Input - factory function for i18n support
export const updateProjectInputSchemaFactory = (t: (key: string) => string) =>
  z.object({
    name: z.string().min(1, t('projects.validation.nameRequired')),
    description: z.string().optional(),
  });

// Default schema for backward compatibility
export const updateProjectInputSchema = z.object({
  name: z.string().min(1, 'Project name is required'),
  description: z.string().optional(),
});
export type UpdateProjectInput = z.infer<typeof updateProjectInputSchema>;

// Project List schema for table display
export const projectListSchema = z.array(projectSchema);
export type ProjectList = z.infer<typeof projectListSchema>;

// Update Project Profiles Input schema - factory function for i18n support
export const updateProjectProfilesInputSchemaFactory = (t: (key: string) => string) =>
  z
    .object({
      activeProfile: z.string(),
      profiles: z
        .array(
          z.object({
            name: z.string().min(1, t('projects.profiles.validation.nameRequired')),
            channelIDs: z.array(z.number()).optional().nullable(),
            channelTags: z.array(z.string()).optional().nullable(),
            channelTagsMatchMode: channelTagsMatchModeSchema.optional().nullable(),
          })
        )
        .min(1, t('projects.profiles.validation.atLeastOneProfile')),
    })
    .refine(
      (data) => {
        if (!data.activeProfile) return true;
        return data.profiles.some((p) => p.name === data.activeProfile);
      },
      { message: 'Active profile must exist in the profiles list', path: ['activeProfile'] }
    )
    .refine(
      (data) => {
        const names = data.profiles.map((p) => p.name.toLowerCase().trim());
        return new Set(names).size === names.length;
      },
      { message: 'Profile names must be unique', path: ['profiles'] }
    );
export type UpdateProjectProfilesInput = z.infer<ReturnType<typeof updateProjectProfilesInputSchemaFactory>>;

// Project quota form schema - factory function for i18n support
export const projectQuotaFormSchemaFactory = (t: (key: string) => string) =>
  z
    .object({
      enabled: z.boolean(),
      requests: z.number().nullable(),
      totalTokens: z.number().nullable(),
      cost: z.number().nullable(),
      periodType: z.enum(['all_time', 'past_duration', 'calendar_duration']),
      pastDurationValue: z.number().nullable(),
      pastDurationUnit: z.enum(['minute', 'hour', 'day']),
      calendarDurationUnit: z.enum(['day', 'month']),
    })
    .superRefine((data, ctx) => {
      if (!data.enabled) return;

      const limits: Array<{ key: 'requests' | 'totalTokens' | 'cost'; value: number | null }> = [
        { key: 'requests', value: data.requests },
        { key: 'totalTokens', value: data.totalTokens },
        { key: 'cost', value: data.cost },
      ];

      if (limits.every((limit) => limit.value == null)) {
        ctx.addIssue({
          code: 'custom',
          message: t('projects.quota.validation.atLeastOneLimit'),
          path: ['requests'],
        });
      }

      for (const limit of limits) {
        if (limit.value != null && limit.value <= 0) {
          ctx.addIssue({
            code: 'custom',
            message: t('projects.quota.validation.positiveNumber'),
            path: [limit.key],
          });
        }
      }

      if (data.periodType === 'past_duration' && (data.pastDurationValue == null || data.pastDurationValue <= 0)) {
        ctx.addIssue({
          code: 'custom',
          message: t('projects.quota.validation.pastDurationRequired'),
          path: ['pastDurationValue'],
        });
      }
    });
export type ProjectQuotaFormValues = z.infer<ReturnType<typeof projectQuotaFormSchemaFactory>>;

export const emptyProjectQuotaFormValues: ProjectQuotaFormValues = {
  enabled: false,
  requests: null,
  totalTokens: null,
  cost: null,
  periodType: 'all_time',
  pastDurationValue: 1,
  pastDurationUnit: 'day',
  calendarDurationUnit: 'day',
};

export function projectQuotaToFormValues(quota: ProjectQuota | null | undefined): ProjectQuotaFormValues {
  if (!quota) {
    return { ...emptyProjectQuotaFormValues };
  }

  return {
    enabled: true,
    requests: quota.requests ?? null,
    totalTokens: quota.totalTokens ?? null,
    cost: quota.cost ?? null,
    periodType: quota.period.type,
    pastDurationValue: quota.period.pastDuration?.value ?? 1,
    pastDurationUnit: quota.period.pastDuration?.unit ?? 'day',
    calendarDurationUnit: quota.period.calendarDuration?.unit ?? 'day',
  };
}

// toProjectQuotaInput converts the form values to the APIKeyQuotaInput payload; a disabled quota is sent as null to clear it.
export function toProjectQuotaInput(values: ProjectQuotaFormValues): ProjectQuota | null {
  if (!values.enabled) {
    return null;
  }

  const period: ProjectQuotaPeriod =
    values.periodType === 'past_duration'
      ? {
          type: 'past_duration',
          pastDuration: { value: values.pastDurationValue ?? 1, unit: values.pastDurationUnit },
          calendarDuration: null,
        }
      : values.periodType === 'calendar_duration'
        ? {
            type: 'calendar_duration',
            pastDuration: null,
            calendarDuration: { unit: values.calendarDurationUnit },
          }
        : {
            type: 'all_time',
            pastDuration: null,
            calendarDuration: null,
          };

  return {
    requests: values.requests ?? null,
    totalTokens: values.totalTokens ?? null,
    cost: values.cost ?? null,
    period,
  };
}
