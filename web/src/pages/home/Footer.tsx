import { Anchor, Box, HStack, VStack } from "@hope-ui/solid"
import { Link } from "@solidjs/router"
import { createEffect, createSignal, onCleanup, Show } from "solid-js"
import { AnchorWithBase } from "~/components"
import { useT } from "~/hooks"
import { getSettingBool, me } from "~/store"
import { Resp, UserMethods } from "~/types"
import { getFileSize, r } from "~/utils"

interface DownloadStats {
  download_count: number
  download_bytes: number
}

const getCustomFooterHtml = () => {
  const tpl = document.getElementById("custom-footer-template")
  return tpl instanceof HTMLTemplateElement ? tpl.innerHTML : ""
}

export const Footer = () => {
  const t = useT()
  const showStats = () => getSettingBool("show_download_stats")
  const [stats, setStats] = createSignal<DownloadStats | null>(null)
  const customFooterHtml = getCustomFooterHtml()

  createEffect(() => {
    if (!showStats()) {
      setStats(null)
      return
    }
    let cancelled = false
    onCleanup(() => {
      cancelled = true
    })
    ;(r.get("/public/download_stats") as Promise<Resp<DownloadStats>>)
      .then((resp) => {
        if (!cancelled && resp.code === 200 && resp.data) {
          setStats(resp.data)
        }
      })
      .catch(() => {
        if (!cancelled) {
          setStats(null)
        }
      })
  })

  return (
    <VStack class="footer" w="$full" py="$4" spacing="$1">
      <Show when={showStats() && stats()}>
        {(data) => (
          <HStack spacing="$2" fontSize="$sm" color="$neutral11">
            <span>
              {t("home.footer.download_count", {
                count: data().download_count.toLocaleString(),
              })}
            </span>
            <Show when={data().download_bytes > 0}>
              <span>|</span>
              <span>
                {t("home.footer.download_traffic", {
                  size: getFileSize(data().download_bytes),
                })}
              </span>
            </Show>
          </HStack>
        )}
      </Show>
      <HStack spacing="$1">
        <Anchor href="https://github.com/OpenListTeam/OpenList" external>
          {t("home.footer.powered_by")}
        </Anchor>
        <span>|</span>
        <AnchorWithBase
          as={Link}
          href={UserMethods.is_guest(me()) ? "/@login" : "/@manage"}
        >
          {t(UserMethods.is_guest(me()) ? "login.login" : "home.footer.manage")}
        </AnchorWithBase>
      </HStack>
      <Show when={customFooterHtml}>
        <Box
          class="custom-footer"
          fontSize="$sm"
          textAlign="center"
          innerHTML={customFooterHtml}
        />
      </Show>
    </VStack>
  )
}
