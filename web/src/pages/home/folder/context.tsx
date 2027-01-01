import { createContext, JSXElement, useContext } from "solid-js"
import { useContextMenu } from "solid-contextmenu"
import { useLink, usePath, useRouter, useUtil } from "~/hooks"
import { useSelectWithMouse } from "./helper"
import { Obj } from "~/types"

export interface FolderItemContextValue {
  isHide: (obj: Obj) => boolean
  setPathAs: (path: string, dir?: boolean, push?: boolean) => void
  showMenu: ReturnType<typeof useContextMenu>["show"]
  pushHref: (to: string) => string
  to: ReturnType<typeof useRouter>["to"]
  rawLink: (obj: Obj, encodeAll?: boolean) => string
  openWithDoubleClick: () => boolean
  toggleWithClick: () => boolean
  restoreSelectionCache: () => boolean
}

const FolderItemContext = createContext<FolderItemContextValue>()

function createFolderItemContextValue(): FolderItemContextValue {
  const { isHide } = useUtil()
  const { setPathAs } = usePath()
  const { show } = useContextMenu({ id: 1 })
  const { pushHref, to } = useRouter()
  const { rawLink } = useLink()
  const { openWithDoubleClick, toggleWithClick, restoreSelectionCache } =
    useSelectWithMouse()
  return {
    isHide,
    setPathAs,
    showMenu: show,
    pushHref,
    to,
    rawLink,
    openWithDoubleClick,
    toggleWithClick,
    restoreSelectionCache,
  }
}

export const FolderItemProvider = (props: { children: JSXElement }) => {
  const value = createFolderItemContextValue()
  return (
    <FolderItemContext.Provider value={value}>
      {props.children}
    </FolderItemContext.Provider>
  )
}

export const useFolderItemContext = (): FolderItemContextValue => {
  return useContext(FolderItemContext) ?? createFolderItemContextValue()
}
