import type { Paging } from './ui'

export const currentStates = {
  active: 'Включена', priming: 'Ожидает первой проверки', paused: 'На паузе',
}
export const states = { ...currentStates, retired: 'В архиве' }

export interface FeedListData {
  Archived: number
  Query: string
  State: keyof typeof states | ''
  Paging: Paging
}

interface FeedStatus {
  ID: string
  Revision: string
  Host: string
  Format: string
  State: keyof typeof states
  IntervalMinutes: number
  ErrorCount: number
  Error: string
  Summary: string
  Blocked: boolean
  LastAttempt: number | null
  LastSuccess: number | null
  Next: number | null
  Retry: number | null
  LimitedUntil: number | null
  Baseline: number | null
}

export interface DirectFeed extends FeedStatus {
  SubscriptionID: string
  Name: string
  URLMask: boolean
  Attempts: number
  EnabledAt: number | null
  LeaseUntil: number | null
}

export interface SectionFeed extends FeedStatus {
  FeedID: string
  Shared: string
}

export interface SourceRule {
  ID: string
  Revision: string
  Name: string
  Host: string
  HomeURL: string
  Question: string
  PathPrefix: string
  Subscriptions: SectionFeed[]
  Paging: Paging
}
