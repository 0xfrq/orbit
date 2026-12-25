import { zodResolver } from "@hookform/resolvers/zod";
import { useMutation } from "@tanstack/react-query";
import { useForm } from "react-hook-form";
import { Link, useNavigate } from "react-router-dom";
import { z } from "zod";
import { AuthLayout } from "../components/AuthLayout";
import { OrbitMark } from "../components/Brand";
import { Button, Card, CardContent, ErrorText, Input, Label } from "../components/ui";
import { useAuth } from "../lib/auth";
import { errorMessage } from "../lib/utils";

const schema = z.object({
  email: z.string().email("Enter a valid email address"),
  password: z.string().min(1, "Password is required"),
});
type FormValues = z.infer<typeof schema>;

export default function LoginPage() {
  const { login } = useAuth();
  const navigate = useNavigate();
  const { register, handleSubmit, formState: { errors } } = useForm<FormValues>({ resolver: zodResolver(schema) });
  const mutation = useMutation({
    mutationFn: (v: FormValues) => login(v.email, v.password),
    onSuccess: () => navigate("/", { replace: true }),
  });

  return (
    <AuthLayout>
      <div className="grid w-full max-w-4xl items-center gap-10 md:grid-cols-[1.1fr_0.9fr]">
        <div className="hidden flex-col gap-4 md:flex">
          <div className="flex items-center gap-3">
            <OrbitMark className="h-11 w-11" />
            <span className="font-display text-3xl font-semibold text-white">Orbit</span>
          </div>
          <h2 className="font-display text-4xl font-semibold leading-tight text-white">Ship code.<br />Stay in orbit.</h2>
          <p className="max-w-sm text-sm leading-relaxed text-slate-300">
            Self-hosted deployments with a real pipeline: build, push, roll out and observe your workloads on Kubernetes.
          </p>
          <ul className="mt-2 list-disc space-y-2 pl-5 text-sm text-slate-300 marker:text-cyan-300">
            <li>Immutable releases with rollback</li>
            <li>Encrypted secrets and environment variables</li>
            <li>Live runtime status and logs</li>
          </ul>
        </div>
        <Card>
          <CardContent className="p-6">
            <h1 className="font-display text-2xl font-semibold text-white">Sign in to Orbit</h1>
            <p className="mt-1 text-sm text-slate-400">Use your Orbit account credentials.</p>
            <form onSubmit={handleSubmit((v) => mutation.mutate(v))} className="mt-6 space-y-4" noValidate>
              <div>
                <Label htmlFor="email">Email</Label>
                <Input id="email" type="email" autoComplete="email" placeholder="you@example.com" {...register("email")} />
                <ErrorText>{errors.email?.message}</ErrorText>
              </div>
              <div>
                <Label htmlFor="password">Password</Label>
                <Input id="password" type="password" autoComplete="current-password" placeholder="Your password" {...register("password")} />
                <ErrorText>{errors.password?.message}</ErrorText>
              </div>
              {mutation.error ? <ErrorText>{errorMessage(mutation.error)}</ErrorText> : null}
              <Button type="submit" className="w-full" disabled={mutation.isPending}>
                {mutation.isPending ? "Signing in…" : "Sign in"}
              </Button>
            </form>
            <p className="mt-6 text-center text-sm text-slate-300">
              New to Orbit? <Link to="/register" className="inline-flex min-h-11 items-center px-1 text-cyan-300 hover:text-cyan-200">Create an account</Link>
            </p>
          </CardContent>
        </Card>
      </div>
    </AuthLayout>
  );
}
