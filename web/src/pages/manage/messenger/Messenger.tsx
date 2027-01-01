import { Button, Heading, HStack, Input, VStack } from "@hope-ui/solid"
import { Component, createSignal, For, onCleanup } from "solid-js"
import { createStore, produce } from "solid-js/store"
import { Dynamic } from "solid-js/web"
import { useFetch, useT } from "~/hooks"
import { PEmptyResp, PResp } from "~/types"
import {
  computeAdaptivePollDelay,
  handleRespWithNotifySuccess,
  handleRespWithoutNotify,
  notify,
  r,
  subscribeEnvironmentChange,
} from "~/utils"
import { StringShow, ImageShow } from "./Show"

export interface Message {
  type: string
  content: any
}

export const Shower: Record<string, Component<Message>> = {
  string: StringShow,
  image: ImageShow,
}

export const Messenger = () => {
  const t = useT()
  notify.info(t("manage.messenger-tips"))
  const [toSend, setToSend] = createSignal("")
  const [getLoading, getR] = useFetch((): PResp<Message> =>
    r.post("/admin/message/get"),
  )
  const [sendLoading, sendR] = useFetch((): PEmptyResp =>
    r.post("/admin/message/send", {
      message: toSend(),
    }),
  )
  const [received, setReceived] = createStore<Message[]>([])
  let inFlight = false
  let lastDurationMs = 50
  let lastChanged = false
  let idleStreak = 0
  const get = async () => {
    if (document.hidden || inFlight) return
    inFlight = true
    const startedAt =
      typeof performance !== "undefined" ? performance.now() : Date.now()
    let gotMessage = false
    try {
      const resp = await getR()
      handleRespWithoutNotify(resp, (msg) => {
        gotMessage = true
        setReceived(produce((msgs) => msgs.push(msg)))
      })
    } finally {
      const endedAt =
        typeof performance !== "undefined" ? performance.now() : Date.now()
      lastDurationMs = Math.max(1, endedAt - startedAt)
      lastChanged = gotMessage
      idleStreak = gotMessage ? 0 : idleStreak + 1
      inFlight = false
    }
  }
  const send = async () => {
    const resp = await sendR()
    handleRespWithNotifySuccess(resp)
  }
  let disposed = false
  let timer: ReturnType<typeof setTimeout> | undefined
  const scheduleNext = () => {
    if (disposed || document.hidden) return
    if (timer !== undefined) clearTimeout(timer)
    const delay = computeAdaptivePollDelay({
      lastDurationMs,
      changed: lastChanged,
      idleStreak,
    })
    timer = setTimeout(async () => {
      timer = undefined
      if (disposed || document.hidden) return
      await get()
      scheduleNext()
    }, delay)
  }
  scheduleNext()
  const onEnvOrVisibilityChange = () => {
    if (document.hidden) {
      if (timer !== undefined) {
        clearTimeout(timer)
        timer = undefined
      }
      return
    }
    idleStreak = 0
    get().finally(scheduleNext)
  }
  document.addEventListener("visibilitychange", onEnvOrVisibilityChange)
  const unsubscribeEnv = subscribeEnvironmentChange(onEnvOrVisibilityChange)
  onCleanup(() => {
    disposed = true
    if (timer !== undefined) clearTimeout(timer)
    unsubscribeEnv()
    document.removeEventListener("visibilitychange", onEnvOrVisibilityChange)
  })
  return (
    <VStack spacing="$2" h="$full" alignItems="start">
      <VStack
        w="$full"
        spacing="$2"
        alignItems="start"
        p="$2"
        rounded="$lg"
        border="1px solid var(--hope-colors-neutral6)"
      >
        <Heading size="xl">{t("manage.received_msgs")}</Heading>
        <For each={received}>
          {(item) => <Dynamic component={Shower[item.type]} {...item} />}
        </For>
      </VStack>
      <Input
        w="$full"
        value={toSend()}
        onInput={(e) => setToSend(e.currentTarget.value)}
      />
      <HStack spacing="$2">
        <Button colorScheme="accent" loading={getLoading()} onClick={get}>
          {t("manage.receive")}
        </Button>
        <Button loading={sendLoading()} onClick={send}>
          {t("manage.send")}
        </Button>
      </HStack>
    </VStack>
  )
}

export default Messenger
