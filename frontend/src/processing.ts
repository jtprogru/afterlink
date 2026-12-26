import type { Paging } from './ui'

interface BatchArticle {
  ArticleID: string
  Title: string
}

interface Batch {
  ID: string
  Kind: string
  State: string
  Result: string
  Tone: string
  CreatedAt: number | null
  Total: number
  Finished: number
  Succeeded: number
  Failed: number
  Cancelled: number
  CanControl: boolean
  Single: BatchArticle | null
  Operation: string
}

interface Job extends BatchArticle {
  ID: string
  State: string
  Status: string
  Operation: string
  Stage: string
  Error: string
  Warning: string
  Attempts: number
  UpdatedAt: number | null
  NextAt: number | null
}

export interface Schedule {
  ID: string
  Zone: string
  Cap: string
  Period: number
  NextAt: number | null
}

interface TimerRun {
  ScheduledAt: number | null
  RunAt: number | null
  Reason: string
  FirstSeq: string
  LastSeq: string
  Batch: Batch | null
}

interface Preview {
  Limit: string
  Expected: string
  Estimate: string
  Count: number
  Requests: number
  Missing: number
  Busy: number
  Check: number
  Failed: number
  Saved: number
}

export interface ProcessingData {
  Status: string
  Filters: { Value: string; Label: string; Count: number }[]
  Counts: Record<string, number>
  Running: BatchArticle[]
  Retries: (BatchArticle & { FailedJobID: string })[]
  Limits: { Key: string; Reason: string; Until: number; Remaining: number }[]
  Worker: string
  TimerCommand: string
  Heartbeat: number | null
  NextRetry: number | null
  Preview: Preview
  Schedule: Schedule | null
  Plan: Schedule
  Checked: boolean
  Conflict: boolean
  Zones: string[]
  History: Batch[]
  BatchID: string
  Jobs: Job[]
  Runs: TimerRun[]
  Paging: Paging
  JobPaging: Paging
  RetryPaging: Paging
  RunPaging: Paging
}
