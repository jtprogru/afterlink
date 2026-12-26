export interface ArticleMeta {
  Title: string
  Author: string
  Site: string
  Published: string | null
  ModifiedAt: number | null
  Topics: string[]
  Types: string[]
  Complexity: string
}

export interface ArticleVersion {
  ID: string
  Title: string
  CreatedAt: number | null
  Origin: string
  HTMLSize: number
  HasMD: boolean
  MDSize: number
}

export function htmlOrigin(origin: string) {
  if (origin === 'manual') return 'Из браузера'
  if (origin === 'auto') return 'С сайта'
  return 'Происхождение неизвестно'
}
