import { Box, Flex, Grid, Heading, Text, VStack } from "@hope-ui/solid"
import { For, Show, createMemo } from "solid-js"
import { ImageItem } from "./ImageItem"
import { smartCountMsg, local, objStore } from "~/store"
import { GridItem } from "./GridItem"
import { ObjType, StoreObj } from "~/types"
import { useT } from "~/hooks"
import { useSelectWithMouse } from "./helper"

const ImageLayout = (props: { images: StoreObj[] }) => {
  const t = useT()
  const indexedFolders = createMemo(() => {
    const out: { obj: StoreObj; index: number }[] = []
    for (let i = 0; i < objStore.objs.length; i++) {
      const obj = objStore.objs[i]
      if (obj.is_dir) out.push({ obj, index: i })
    }
    return out
  })
  const indexedImages = createMemo(() => {
    const out: { obj: StoreObj; index: number }[] = []
    for (let i = 0; i < objStore.objs.length; i++) {
      const obj = objStore.objs[i]
      if (obj.type === ObjType.IMAGE) out.push({ obj, index: i })
    }
    return out
  })
  const renderFolders = () => (
    <Grid
      w="$full"
      gap="$1"
      templateColumns="repeat(auto-fill, minmax(100px,1fr))"
      class="image-folders"
    >
      <For each={indexedFolders()}>
        {(item) => <GridItem obj={item.obj} index={item.index} />}
      </For>
    </Grid>
  )
  const { registerSelectContainer, captureContentMenu } = useSelectWithMouse()
  registerSelectContainer()
  return (
    <VStack
      oncapture:contextmenu={captureContentMenu}
      class="viselect-container"
      spacing="$2"
      w="$full"
    >
      <Show when={local["show_count_msg"] === "visible"}>
        <Box w="100%" textAlign="left" pl="$2">
          <Text size="sm" color="$neutral11">
            {smartCountMsg(ObjType.IMAGE)}
          </Text>
        </Box>
      </Show>
      <Show when={local["show_folder_in_image_view"] === "top"}>
        {renderFolders()}
      </Show>
      <Show
        when={props.images.length > 0}
        fallback={<Heading m="$2">{t("home.no_images")}</Heading>}
      >
        <Flex w="$full" gap="$1" flexWrap="wrap" class="image-images">
          <For each={indexedImages()}>
            {(item) => <ImageItem obj={item.obj} index={item.index} />}
          </For>
        </Flex>
      </Show>
      <Show when={local["show_folder_in_image_view"] === "bottom"}>
        {renderFolders()}
      </Show>
    </VStack>
  )
}

export default ImageLayout
