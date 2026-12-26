import { lazy, Suspense } from "solid-js"
import { useTitle } from "~/hooks"
import { getSetting } from "~/store"
import { notify } from "~/utils"
import { Body } from "./Body"
import { Footer } from "./Footer"
import { Header } from "./header/Header"
import { Toolbar } from "./toolbar/Toolbar"

const Markdown = lazy(() =>
  import("~/components/Markdown").then((m) => ({ default: m.Markdown })),
)

const Index = () => {
  useTitle(getSetting("site_title"))
  const announcement = getSetting("announcement")
  if (announcement) {
    notify.render(
      <Suspense>
        <Markdown children={announcement} />
      </Suspense>,
    )
  }
  return (
    <>
      <Header />
      <Toolbar />
      <Body />
      <Footer />
    </>
  )
}

export default Index
