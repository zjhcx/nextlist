import { HStack, Text } from "@hope-ui/solid"
import { RenameObj } from "~/types"
import { hoverColor } from "~/utils"

export const RenameItem = (props: { obj: RenameObj; index: number }) => {
  return (
    <HStack
      class="list-item"
      w="$full"
      p="$2"
      rounded="$lg"
      transition="background-color 150ms ease, transform 150ms ease"
      _hover={{
        transform: "scale(1.01)",
        bgColor: hoverColor(),
      }}
    >
      <Text
        w={{ "@initial": "50%", "@md": "50%" }}
        class="name"
        css={{
          whiteSpace: "nowrap",
          overflow: "hidden",
          textOverflow: "ellipsis",
        }}
        title={props.obj.src_name}
      >
        {props.obj.src_name}
      </Text>

      <Text
        w={{ "@initial": "50%", "@md": "50%" }}
        class="name"
        css={{
          whiteSpace: "nowrap",
          overflow: "hidden",
          textOverflow: "ellipsis",
        }}
        title={props.obj.new_name}
      >
        {props.obj.new_name}
      </Text>
    </HStack>
  )
}
