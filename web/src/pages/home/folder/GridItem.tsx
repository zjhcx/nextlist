import { Center, VStack, Icon, Text } from "@hope-ui/solid"
import { batch, Show } from "solid-js"
import { CenterLoading, LinkWithBase, ImageWithError } from "~/components"
import { checkboxOpen, getMainColor, local, selectIndex } from "~/store"
import { ObjType, StoreObj } from "~/types"
import { bus, hoverColor } from "~/utils"
import { getIconByObj } from "~/utils/icon"
import { useFolderItemContext } from "./context"
import { ItemCheckbox } from "./helper"

export const GridItem = (props: { obj: StoreObj; index: number }) => {
  const {
    isHide,
    setPathAs,
    showMenu,
    pushHref,
    to,
    openWithDoubleClick,
    toggleWithClick,
    restoreSelectionCache,
  } = useFolderItemContext()
  if (isHide(props.obj)) {
    return null
  }
  const objIcon = (
    <Icon
      color={getMainColor()}
      boxSize={`${parseInt(local["grid_item_size"]) - 30}px`}
      as={getIconByObj(props.obj)}
    />
  )
  const itemHref = () => pushHref(props.obj.name)
  return (
    <VStack
      classList={{ selected: !!props.obj.selected }}
      class="grid-item viselect-item"
      data-index={props.index}
      w="$full"
      p="$1"
      spacing="$1"
      rounded="$lg"
      transition="background-color 150ms ease, transform 150ms ease"
      _hover={{
        transform: "scale(1.06)",
        bgColor: hoverColor(),
      }}
      as={LinkWithBase}
      href={itemHref()}
      cursor={
        openWithDoubleClick() || toggleWithClick() ? "default" : "pointer"
      }
      bgColor={props.obj.selected ? hoverColor() : undefined}
      on:dblclick={() => {
        if (!openWithDoubleClick()) return
        selectIndex(props.index, true, true)
        to(itemHref())
      }}
      on:click={(e: MouseEvent) => {
        e.preventDefault()
        if (openWithDoubleClick()) return
        if (e.ctrlKey || e.metaKey || e.shiftKey) return
        if (!restoreSelectionCache()) return
        if (toggleWithClick())
          return selectIndex(props.index, !props.obj.selected)
        to(itemHref())
      }}
      onMouseEnter={() => {
        setPathAs(props.obj.name, props.obj.is_dir, true)
      }}
      onContextMenu={(e: MouseEvent) => {
        batch(() => {
          // if (!checkboxOpen()) {
          //   toggleCheckbox();
          // }
          selectIndex(props.index, true, true)
        })
        showMenu(e, { props: props.obj })
      }}
    >
      <Center
        class="item-thumbnail"
        h={`${parseInt(local["grid_item_size"])}px`}
        w="$full"
        cursor={props.obj.type !== ObjType.IMAGE ? "inherit" : "pointer"}
        on:click={(e: MouseEvent) => {
          if (props.obj.type !== ObjType.IMAGE) return
          if (e.ctrlKey || e.metaKey || e.shiftKey) return
          if (!restoreSelectionCache()) return
          bus.emit("gallery", props.obj.name)
          e.preventDefault()
          e.stopPropagation()
        }}
        pos="relative"
      >
        <Show when={checkboxOpen()}>
          <ItemCheckbox
            pos="absolute"
            left="$1"
            top="$1"
            // colorScheme="neutral"
            on:mousedown={(e: MouseEvent) => {
              e.stopPropagation()
            }}
            on:click={(e: MouseEvent) => {
              e.stopPropagation()
            }}
            checked={props.obj.selected}
            onChange={(e: any) => {
              selectIndex(props.index, e.target.checked)
            }}
          />
        </Show>
        <Show when={props.obj.thumb} fallback={objIcon}>
          <ImageWithError
            maxH="$full"
            maxW="$full"
            rounded="$lg"
            shadow="$md"
            fallback={<CenterLoading size="lg" />}
            fallbackErr={objIcon}
            src={props.obj.thumb}
            loading="lazy"
          />
        </Show>
      </Center>
      <Text
        css={{
          whiteSpace: "nowrap",
          textOverflow: "ellipsis",
        }}
        w="$full"
        overflow="hidden"
        textAlign="center"
        fontSize="$sm"
        title={props.obj.name}
      >
        {props.obj.name}
      </Text>
    </VStack>
  )
}
