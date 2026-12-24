import { createFileRoute } from "@tanstack/react-router";
import { MasterChiefView } from "../components/masterchief/MasterChiefView";

export const Route = createFileRoute("/_shell/masterchief")({ component: MasterChiefView });
