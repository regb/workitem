import { DropdownMenuItem, DropdownMenuSub, DropdownMenuSubContent, DropdownMenuSubTrigger } from '@/components/ui/dropdown-menu'
import { startItem } from '@/lib/actions'
import { machineName } from '@/lib/placements'
import { useMachines } from '@/lib/queries'

// StartOnMenu starts an item that never had a workspace on a chosen machine.
// Afterwards its machine is fixed. Nothing shows while there is one machine.
export function StartOnMenu({ id }: { id: string }) {
  const { data: machines = [] } = useMachines()
  if (machines.length < 2) return null
  return (
    <DropdownMenuSub>
      <DropdownMenuSubTrigger>Start on</DropdownMenuSubTrigger>
      <DropdownMenuSubContent>
        {machines.map(machine => (
          <DropdownMenuItem key={machine.name} onSelect={() => startItem(id, false, machine.name)}>
            {machineName(machine)}
          </DropdownMenuItem>
        ))}
      </DropdownMenuSubContent>
    </DropdownMenuSub>
  )
}
