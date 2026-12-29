import { Obj } from "."

export interface Resp<T> {
  code: number
  message: string
  data: T
}

export type PageResp<T> = Resp<{
  content: T[]
  total: number
}>

export type FsListResp = Resp<{
  content: Obj[]
  total: number
  readme: string
  header: string
  write: boolean
  write_content_bypass: boolean
  provider: string
  direct_upload_tools?: string[]
}>

export type SearchNode = {
  parent: string
  name: string
  is_dir: boolean
  size: number
  path: string
  type: number
}

export type FsSearchResp = PageResp<SearchNode>

export type FsGetResp = Resp<
  Obj & {
    raw_url: string
    readme: string
    header: string
    provider: string
    related: Obj[]
  }
>

export interface FileInfo {
  id: number
  path_hash: string
  path: string
  storage_id: number
  provider: string
  name: string
  extension: string
  category: "video" | "image" | "audio" | "document" | "binary" | string
  mime_type: string
  file_size: number
  source_mod_time: number
  source_create_time: number
  title: string
  author: string
  description: string
  doc_created_at: number
  doc_modified_at: number
  width: number
  height: number
  duration_ms: number
  bitrate: number
  sample_rate: number
  channels: number
  frame_rate: number
  codec: string
  container: string
  album: string
  genre: string
  year: number
  track: number
  page_count: number
  word_count: number
  sample_size: number
  entropy: number
  header_hex: string
  extra_json: string
  parser_version: number
  read_bytes: number
  status: string
  error_msg: string
  extracted_at: string
  updated_at: string
}

export type FsInfoResp = Resp<{
  info: FileInfo
  cached: boolean
  shared: boolean
}>

export type EmptyResp = Resp<{}>

export type PResp<T> = Promise<Resp<T>>
export type PPageResp<T> = Promise<PageResp<T>>
export type PEmptyResp = Promise<EmptyResp>
