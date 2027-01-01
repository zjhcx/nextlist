import {
  lazy,
  createEffect,
  createMemo,
  onCleanup,
  Switch,
  Match,
  on,
} from "solid-js"
import { layout } from "~/store"
import { ContextMenu } from "./context-menu"
import { Pager } from "./Pager"
import { useLink } from "~/hooks"
import { objStore, local } from "~/store"
import { ObjType } from "~/types"
import { bus } from "~/utils"
import type { LightGallery } from "lightgallery/lightgallery"
import { Search } from "./Search"
import { FolderItemProvider } from "./context"

const ListLayout = lazy(() => import("./List"))
const GridLayout = lazy(() => import("./Grid"))
const ImageLayout = lazy(() => import("./Images"))

const Folder = () => {
  const { rawLink } = useLink()
  const images = createMemo(() =>
    objStore.objs.filter((obj) => obj.type === ObjType.IMAGE),
  )

  let dynamicGallery: LightGallery | undefined
  let galleryInitPromise: Promise<LightGallery | undefined> | undefined
  let disposed = false

  const initGallery = async () => {
    const [
      { default: lightGallery },
      { default: lgThumbnail },
      { default: lgZoom },
      { default: lgRotate },
      { default: lgAutoplay },
      { default: lgFullscreen },
    ] = await Promise.all([
      import("lightgallery"),
      import("lightgallery/plugins/thumbnail"),
      import("lightgallery/plugins/zoom"),
      import("lightgallery/plugins/rotate"),
      import("lightgallery/plugins/autoplay"),
      import("lightgallery/plugins/fullscreen"),
      import("lightgallery/css/lightgallery-bundle.css"),
    ])
    if (disposed) return undefined
    const gallery = lightGallery(document.createElement("div"), {
      addClass: "lightgallery-container",
      dynamic: true,
      thumbnail: local["show_gallery_thumbnails"] === "visible",
      plugins: [lgZoom, lgThumbnail, lgRotate, lgAutoplay, lgFullscreen],
      dynamicEl: images().map((obj) => {
        const raw = rawLink(obj, true)
        return {
          src: raw,
          thumb: obj.thumb === "" ? raw : obj.thumb,
          subHtml: `<h4>${obj.name}</h4>`,
        }
      }),
    })
    dynamicGallery = gallery
    return gallery
  }
  createEffect(
    on([images, () => local["show_gallery_thumbnails"]], () => {
      dynamicGallery?.destroy()
      dynamicGallery = undefined
      galleryInitPromise = undefined
    }),
  )
  bus.on("gallery", async (name) => {
    if (!dynamicGallery) {
      if (!galleryInitPromise) {
        galleryInitPromise = initGallery()
      }
      await galleryInitPromise
    }
    if (disposed || !dynamicGallery) return
    dynamicGallery.openGallery(images().findIndex((obj) => obj.name === name))
  })
  onCleanup(() => {
    disposed = true
    bus.off("gallery")
    dynamicGallery?.destroy()
  })
  return (
    <FolderItemProvider>
      <Switch>
        <Match when={layout() === "list"}>
          <ListLayout />
        </Match>
        <Match when={layout() === "grid"}>
          <GridLayout />
        </Match>
        <Match when={layout() === "image"}>
          <ImageLayout images={images()} />
        </Match>
      </Switch>
      <Pager />
      <Search />
      <ContextMenu />
    </FolderItemProvider>
  )
}

export default Folder
