// d3-force-3d publishes no types; these declare the part the graph layout
// calls.
declare module 'd3-force-3d' {
  export interface SimulationNode {
    index?: number
    x?: number
    y?: number
    z?: number
    vx?: number
    vy?: number
    vz?: number
    fx?: number | null
    fy?: number | null
    fz?: number | null
  }

  export interface SimulationLink<N extends SimulationNode> {
    source: N
    target: N
  }

  export interface Force<N extends SimulationNode> {
    (alpha: number): void
    initialize?(nodes: N[]): void
  }

  export interface Simulation<N extends SimulationNode> {
    nodes(nodes: N[]): this
    force(name: string, force: Force<N> | null): this
    alpha(): number
    alpha(alpha: number): this
    alphaMin(): number
    alphaTarget(): number
    alphaTarget(target: number): this
    stop(): this
    tick(iterations?: number): this
  }

  export interface LinkForce<N extends SimulationNode> extends Force<N> {
    links(links: SimulationLink<N>[]): this
    distance(distance: number): this
  }

  export interface ManyBodyForce<N extends SimulationNode> extends Force<N> {
    strength(strength: number): this
  }

  export function forceSimulation<N extends SimulationNode>(
    nodes?: N[],
    numDimensions?: number,
  ): Simulation<N>
  export function forceLink<N extends SimulationNode>(
    links?: SimulationLink<N>[],
  ): LinkForce<N>
  export function forceManyBody<N extends SimulationNode>(): ManyBodyForce<N>
  export function forceCenter<N extends SimulationNode>(
    x?: number,
    y?: number,
    z?: number,
  ): Force<N>
}
