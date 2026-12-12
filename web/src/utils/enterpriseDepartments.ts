import type { EnterpriseDepartment } from '../services/enterprises'

export type DepartmentNode = EnterpriseDepartment & { children: DepartmentNode[] }

export function departmentTree(departments: EnterpriseDepartment[]): DepartmentNode[] {
  const nodes = new Map(departments.map(row => [row.id, { ...row, children: [] as DepartmentNode[] }]))
  const roots: DepartmentNode[] = []
  for (const node of nodes.values()) {
    const parent = nodes.get(node.parent_id)
    if (parent) parent.children.push(node)
    else roots.push(node)
  }
  return roots
}

type DepartmentOption = { id: string; label: string; ancestorIDs: string[] }

export function departmentOptions(departments: EnterpriseDepartment[]): DepartmentOption[] {
  const options: DepartmentOption[] = []
  function visit(node: DepartmentNode, names: string[], ancestorIDs: string[]) {
    const path = [...names, node.name]
    options.push({ id: node.id, label: path.join(' / '), ancestorIDs })
    for (const child of node.children) visit(child, path, [...ancestorIDs, node.id])
  }
  for (const root of departmentTree(departments)) visit(root, [], [])
  return options
}
