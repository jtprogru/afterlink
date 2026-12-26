export interface CatalogOption {
  Value: string
  Label: string
}

export interface CatalogItem {
  ID: string
  Seq: string
  Title: string
  Author: string
  Site: string
  Published: string | null
  Original: string
  Topics: string[]
  Types: string[]
  Complexity: string
  FromInbox: boolean
  Attention: boolean
  MissingCopy: boolean
  HasHistory: boolean
  Readable: boolean
  CanProcess: boolean
  Badges: CatalogOption[]
  Subscriptions: { ID: string; Name: string }[]
}

export function classification(item: CatalogItem) {
  const detail = item.MissingCopy ? 'Нет локальной копии' : `Сложность: ${item.Complexity}`
  return [...item.Topics, ...item.Types, detail].join(' · ')
}

export interface CatalogSummary {
  Counts: Record<string, number>
  Missing: number | null
  Heartbeat: number | null
  Online: boolean
}
