import {
  Badge,
  Box,
  Button,
  createDisclosure,
  Divider,
  HStack,
  Modal,
  ModalBody,
  ModalCloseButton,
  ModalContent,
  ModalFooter,
  ModalHeader,
  ModalOverlay,
  Spinner,
  Text,
  VStack,
} from "@hope-ui/solid"
import { createMemo, createSignal, For, onCleanup, Show } from "solid-js"
import { useRouter, useT } from "~/hooks"
import { me, objStore, password, selectedObjs, userCan } from "~/store"
import { FileInfo, UserMethods } from "~/types"
import {
  bus,
  fsInfo,
  getFileSize,
  handleResp,
  notify,
  pathJoin,
} from "~/utils"
import { useUtil } from "~/hooks"

function formatDuration(ms: number): string {
  if (!ms || ms <= 0) return ""
  const totalSec = Math.floor(ms / 1000)
  const h = Math.floor(totalSec / 3600)
  const m = Math.floor((totalSec % 3600) / 60)
  const s = totalSec % 60
  const pad = (n: number) => n.toString().padStart(2, "0")
  return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`
}

function formatNanoTime(ns: number): string {
  if (!ns || ns <= 0) return ""
  const d = new Date(Math.floor(ns / 1e6))
  if (Number.isNaN(d.getTime())) return ""
  return d.toLocaleString()
}

function formatBitrate(bps: number): string {
  if (!bps || bps <= 0) return ""
  if (bps >= 1_000_000) return `${(bps / 1_000_000).toFixed(2)} Mbps`
  return `${Math.round(bps / 1000)} kbps`
}

const InfoRow = (props: { label: string; value?: string | number }) => {
  const show = () =>
    props.value !== undefined && props.value !== null && props.value !== ""
  return (
    <Show when={show()}>
      <HStack
        w="$full"
        justifyContent="space-between"
        alignItems="flex-start"
        spacing="$4"
      >
        <Text fontSize="$sm" color="$neutral11" flexShrink={0}>
          {props.label}
        </Text>
        <Text
          fontSize="$sm"
          textAlign="right"
          wordBreak="break-all"
          fontFamily={
            props.label.toLowerCase().includes("hex") ? "monospace" : undefined
          }
        >
          {props.value}
        </Text>
      </HStack>
    </Show>
  )
}

export const FileInfoModal = () => {
  const t = useT()
  const { copy } = useUtil()
  const { isOpen, onOpen, onClose } = createDisclosure()
  const { pathname } = useRouter()
  const [loading, setLoading] = createSignal(false)
  const [info, setInfo] = createSignal<FileInfo | null>(null)
  const [cached, setCached] = createSignal(false)
  const [shared, setShared] = createSignal(false)
  const [errorMsg, setErrorMsg] = createSignal("")
  const [targetPath, setTargetPath] = createSignal("")

  const canRefresh = createMemo(
    () => UserMethods.is_admin(me()) || (objStore.write && userCan("write")),
  )

  const extraEntries = createMemo<[string, string][]>(() => {
    const raw = info()?.extra_json
    if (!raw) return []
    try {
      const parsed = JSON.parse(raw) as Record<string, unknown>
      return Object.entries(parsed)
        .filter(([, v]) => v !== null && v !== undefined && v !== "")
        .map(([k, v]) => [k, typeof v === "string" ? v : JSON.stringify(v)])
    } catch {
      return []
    }
  })

  const loadInfo = async (path: string, refresh: boolean) => {
    setLoading(true)
    setErrorMsg("")
    try {
      const resp = await fsInfo(path, password(), refresh)
      handleResp(
        resp,
        (data) => {
          setInfo(data.info)
          setCached(data.cached)
          setShared(data.shared)
        },
        (msg) => setErrorMsg(msg),
      )
    } catch (e: any) {
      setErrorMsg(e?.message || String(e))
    } finally {
      setLoading(false)
    }
  }

  const handler = (name: string) => {
    if (name !== "file_info") return
    const obj = selectedObjs()[0]
    if (!obj || obj.is_dir) return
    const fullPath = pathJoin(pathname(), obj.name)
    setTargetPath(fullPath)
    setInfo(null)
    onOpen()
    void loadInfo(fullPath, false)
  }

  bus.on("tool", handler)
  onCleanup(() => {
    bus.off("tool", handler)
  })

  return (
    <Modal opened={isOpen()} onClose={onClose} size="lg" scrollBehavior="inside">
      <ModalOverlay />
      <ModalContent>
        <ModalCloseButton />
        <ModalHeader>{t("home.file_info.title")}</ModalHeader>
        <ModalBody>
          <Show when={loading()}>
            <HStack justifyContent="center" py="$8" spacing="$3">
              <Spinner />
              <Text>{t("home.file_info.loading")}</Text>
            </HStack>
          </Show>
          <Show when={!loading() && errorMsg()}>
            <Text color="$danger10">{errorMsg()}</Text>
          </Show>
          <Show when={!loading() && info()}>
            {(f) => (
              <VStack spacing="$3" alignItems="stretch">
                <HStack spacing="$2" flexWrap="wrap">
                  <Badge colorScheme="info">{f().category}</Badge>
                  <Show when={f().container}>
                    <Badge colorScheme="neutral">{f().container}</Badge>
                  </Show>
                  <Show when={cached()}>
                    <Badge colorScheme="success">
                      {t("home.file_info.cached")}
                    </Badge>
                  </Show>
                  <Show when={shared()}>
                    <Badge colorScheme="warning">singleflight</Badge>
                  </Show>
                  <Show when={f().read_bytes > 0}>
                    <Badge variant="outline">
                      Range: {getFileSize(f().read_bytes)}
                    </Badge>
                  </Show>
                </HStack>

                <InfoRow label={t("home.file_info.name")} value={f().name} />
                <InfoRow
                  label={t("home.file_info.size")}
                  value={getFileSize(f().file_size)}
                />
                <InfoRow label={t("home.file_info.mime")} value={f().mime_type} />
                <InfoRow
                  label={t("home.file_info.provider")}
                  value={f().provider}
                />

                <Divider />

                <InfoRow
                  label={t("home.file_info.meta_title")}
                  value={f().title}
                />
                <InfoRow
                  label={t("home.file_info.author")}
                  value={f().author}
                />
                <InfoRow
                  label={t("home.file_info.description")}
                  value={f().description}
                />
                <InfoRow
                  label={t("home.file_info.source_created")}
                  value={formatNanoTime(f().source_create_time)}
                />
                <InfoRow
                  label={t("home.file_info.source_modified")}
                  value={formatNanoTime(f().source_mod_time)}
                />
                <InfoRow
                  label={t("home.file_info.doc_created")}
                  value={formatNanoTime(f().doc_created_at)}
                />
                <InfoRow
                  label={t("home.file_info.doc_modified")}
                  value={formatNanoTime(f().doc_modified_at)}
                />

                <Show
                  when={
                    f().width > 0 ||
                    f().height > 0 ||
                    f().duration_ms > 0 ||
                    f().codec ||
                    f().sample_rate > 0 ||
                    f().bitrate > 0
                  }
                >
                  <Divider />
                  <InfoRow
                    label={t("home.file_info.dimensions")}
                    value={
                      f().width > 0 && f().height > 0
                        ? `${f().width} × ${f().height}`
                        : ""
                    }
                  />
                  <InfoRow
                    label={t("home.file_info.duration")}
                    value={formatDuration(f().duration_ms)}
                  />
                  <InfoRow
                    label={t("home.file_info.codec")}
                    value={f().codec}
                  />
                  <InfoRow
                    label={t("home.file_info.frame_rate")}
                    value={f().frame_rate > 0 ? `${f().frame_rate} fps` : ""}
                  />
                  <InfoRow
                    label={t("home.file_info.bitrate")}
                    value={formatBitrate(f().bitrate)}
                  />
                  <InfoRow
                    label={t("home.file_info.sample_rate")}
                    value={f().sample_rate > 0 ? `${f().sample_rate} Hz` : ""}
                  />
                  <InfoRow
                    label={t("home.file_info.channels")}
                    value={f().channels > 0 ? f().channels : ""}
                  />
                </Show>

                <Show
                  when={f().album || f().genre || f().year > 0 || f().track > 0}
                >
                  <Divider />
                  <InfoRow
                    label={t("home.file_info.album")}
                    value={f().album}
                  />
                  <InfoRow
                    label={t("home.file_info.genre")}
                    value={f().genre}
                  />
                  <InfoRow
                    label={t("home.file_info.year")}
                    value={f().year > 0 ? f().year : ""}
                  />
                  <InfoRow
                    label={t("home.file_info.track")}
                    value={f().track > 0 ? f().track : ""}
                  />
                </Show>

                <Show when={f().page_count > 0 || f().word_count > 0}>
                  <Divider />
                  <InfoRow
                    label={t("home.file_info.pages")}
                    value={f().page_count > 0 ? f().page_count : ""}
                  />
                  <InfoRow
                    label={t("home.file_info.words")}
                    value={f().word_count > 0 ? f().word_count : ""}
                  />
                </Show>

                <Show when={f().sample_size > 0 || f().header_hex}>
                  <Divider />
                  <InfoRow
                    label={t("home.file_info.sample_size")}
                    value={
                      f().sample_size > 0 ? getFileSize(f().sample_size) : ""
                    }
                  />
                  <InfoRow
                    label={t("home.file_info.entropy")}
                    value={f().entropy > 0 ? f().entropy.toFixed(4) : ""}
                  />
                  <InfoRow
                    label={t("home.file_info.header_hex")}
                    value={f().header_hex}
                  />
                </Show>

                <Show when={extraEntries().length > 0}>
                  <Divider />
                  <Text fontSize="$sm" fontWeight="$semibold">
                    {t("home.file_info.extra")}
                  </Text>
                  <Box>
                    <VStack spacing="$1_5" alignItems="stretch">
                      <For each={extraEntries()}>
                        {([k, v]) => <InfoRow label={k} value={v} />}
                      </For>
                    </VStack>
                  </Box>
                </Show>

                <Show when={f().error_msg}>
                  <Text fontSize="$xs" color="$warning10">
                    {f().error_msg}
                  </Text>
                </Show>
              </VStack>
            )}
          </Show>
        </ModalBody>
        <ModalFooter>
          <HStack spacing="$2">
            <Show when={info()}>
              <Button
                variant="outline"
                colorScheme="neutral"
                onClick={() => {
                  copy(JSON.stringify(info(), null, 2))
                  notify.success(t("global.copied"))
                }}
              >
                {t("home.file_info.copy_json")}
              </Button>
            </Show>
            <Show when={canRefresh() && targetPath()}>
              <Button
                variant="subtle"
                loading={loading()}
                onClick={() => void loadInfo(targetPath(), true)}
              >
                {t("home.toolbar.refresh")}
              </Button>
            </Show>
            <Button onClick={onClose}>{t("global.close")}</Button>
          </HStack>
        </ModalFooter>
      </ModalContent>
    </Modal>
  )
}
