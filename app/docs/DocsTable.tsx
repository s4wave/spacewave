// DocsTable wraps rendered markdown tables in a horizontal scroll container so a
// wide table scrolls inside the content column instead of forcing the whole
// page to scroll sideways on narrow displays.
export function DocsTable(props: React.TableHTMLAttributes<HTMLTableElement>) {
  return (
    <div className="docs-table-scroll">
      <table {...props} />
    </div>
  )
}
