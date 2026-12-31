import type { ComponentProps } from "react"
import { useSignatureWrites } from "@/hooks/use-signature-writes"
import SignaturesSection from "@/components/profile-signatures"

type Props = Omit<
  ComponentProps<typeof SignaturesSection>,
  | "pending"
  | "creating"
  | "pendingDefaultId"
  | "onCreate"
  | "onUpdate"
  | "onSetDefault"
  | "onDelete"
>

export default function SignaturesTab(props: Props) {
  const signatureWrites = useSignatureWrites(props.items)
  return (
    <SignaturesSection
      {...props}
      pending={signatureWrites.pending}
      creating={signatureWrites.creating}
      pendingDefaultId={signatureWrites.pendingDefaultId}
      onCreate={(form) => signatureWrites.submit({ action: "create", form })}
      onUpdate={(id, changes) => signatureWrites.submit({ action: "update", id, changes })}
      onSetDefault={(id) => void signatureWrites.submit({ action: "default", id })}
      onDelete={(id) => signatureWrites.submit({ action: "delete", id })}
    />
  )
}
