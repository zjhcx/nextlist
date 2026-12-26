import { MaybeLoading } from "~/components"
import { Markdown } from "~/components/Markdown"
import { useFetchText } from "~/hooks"
import { objStore } from "~/store"
import { ext } from "~/utils"

const MdPreview = () => {
  const [content] = useFetchText()
  return (
    <MaybeLoading loading={content.loading}>
      <Markdown
        class="word-wrap"
        children={content()?.content}
        ext={ext(objStore.obj.name)}
        toc
      />
    </MaybeLoading>
  )
}

export default MdPreview
