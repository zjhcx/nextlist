import { createStorageSignal } from "@solid-primitives/storage"
import { createSignal } from "solid-js"

export const [isTocVisible, setVisible] = createSignal(false)
export const [isTocDisabled, setTocDisabled] = createStorageSignal(
  "isMarkdownTocDisabled",
  true,
  {
    serializer: (v: boolean) => JSON.stringify(v),
    deserializer: (v) => JSON.parse(v),
  },
)
